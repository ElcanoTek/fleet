# Interface languages

Fleet supports 18 interface languages: English (`en`), Spanish (`es`), Brazilian Portuguese (`pt`), German (`de`), French (`fr`), Italian (`it`), Hindi (`hi`), Bengali (`bn`), Ukrainian (`uk`), Simplified Chinese (`zh`), Japanese (`ja`), Korean (`ko`), Russian (`ru`), Arabic (`ar`, RTL), Hebrew (`he`, RTL; legacy tag `iw` normalizes to `he`), Polish (`pl`), Dutch (`nl`), and Turkish (`tr`). Choose **Language** on the
sign-in screen or in **Settings → General**. The choice reloads the current
page, retaining its path, query parameters and fragment so every menu and
cached label, and the guides' localized chrome and note, use the same
language. Finish or save an open draft first.

The browser resolves `?lang=en|es|pt|de|fr|it|hi|bn|uk|zh|ja|ko|ru|ar|he|pl|nl|tr`, then `localStorage["elcano.language"]`,
then the host-only `elcano_language` cookie, then walks its full preferred
language list (`navigator.languages`, falling back to `navigator.language`), with
English as the fallback. Regional tags such as `es-MX`, `pt-BR`, `de-AT`, `fr-CA`, `hi-IN`, `bn-BD`, `uk-UA`, `zh-CN`, `ja-JP`, `ko-KR`, `ru-RU`, `ar-SA`, `he-IL`, legacy `iw-IL`, `pl-PL`, `nl-NL`, and `tr-TR` resolve to
the base language. Arabic (`ar`) and Hebrew (`he`) set `dir="rtl"` on `<html>`
both in server-rendered HTML and on the client; all other languages set
`dir="ltr"`. The cookie is a one-year display preference with
`SameSite=Lax` and `Secure` on HTTPS; it is not an authentication credential.
Denied browser storage does not prevent rendering or sign-in. The explicit
URL still carries a selection when storage is unavailable.

The Go gateway uses the explicit language or cookie for sign-in handoff,
passing a supported `ui_locales` value to OIDC and `lang` to the legacy Auth
entry point. Session, state, nonce, PKCE and callback validation are unchanged.
Automatic sign-in keeps the selected language in a short-lived host-only,
HttpOnly `fleet_oidc_language` cookie and restores it in the return URL on
success or failure, so an older browser preference cannot replace it. This
display-only cookie is cleared with the OIDC temporary cookies and on logout.
Server-rendered page metadata uses the request preference, falling back to
the browser's `Accept-Language` header (evaluated in quality order). Each response localizes a copy of branding,
never the shared branding cache. The gateway translates only a few strings
itself, before the bundle loads: the titles of the pages it names (Patrols,
Analytics, the guides) and fleet's own fallback branding in the share
metadata (`pageTitleMessages` and `defaultBrandingMessages`,
`internal/webui/language.go`). Each is a copy of the web catalog's
translation of the same English text, which the SPA shows once it loads, so
change the catalog and copy its value: `TestServerFallbackMatchesCatalog`
fails when a copy differs from its catalog in any language, and
`TestPageTitlesMatchCatalog` renders every titled page in every language
and expects the catalog's title.

## How a page gets its language

Each catalog is about a megabyte, so a page downloads one at most: English is
the source text and needs none. `web/src/main.tsx`, the entry script, is small
and does only this: it reads the language, sets `lang` and `dir`, loads that
catalog (`loadCatalog`, `lib/i18n/catalogs.ts`) and then imports the app
(`src/start.tsx`). The order matters, because many modules translate their
labels once, as they load. So nothing `main.tsx` imports may do that:
`t()` before the catalog is there, or `translate()` for a language the page did
not load, throws under the dev server and in the tests, and falls back to
English in production. `index.html` preloads the app's script, so it downloads
while the catalog does.

The build writes each catalog to `/assets/` as a file of its own, named by the
hash of its content and cached for a year, so a release that does not change a
catalog does not make anyone download it again. `web/tools/startup-budget.ts`
fails `npm run build` when a catalog is bundled with other code or imported
statically, and when the entry script, the app shell or any one page's scripts
outgrow their budget.

If the catalog (or the app's script) does not download, the page reloads itself
once and then shows a card with a **Reload** button, in English when it is the
catalog that is missing ([STALE-CLIENTS.md](STALE-CLIENTS.md)). The saved
language is kept. In vitest every catalog is loaded up front
(`vitest.setup.ts`); `src/main.test.ts` and `e2e/mocked/localization.spec.ts`
cover the real loading.

A new language needs a line in `LANGUAGES` and in `catalogs.ts` (the type check
fails without the second).

## Translated surfaces

The interface catalogs cover chat, projects, approvals, tools, background
tasks, dashboards, settings, administrator screens, accessibility labels,
validation messages, `/help` chrome (navigation, overview, guide titles and
blurbs, and the English-guide notice) and built-in connector/skill descriptions.
Known HTTP error messages are localized where the browser displays them,
including a refusal that wraps another ("invalid setting value: …" around the
setting's own reason) and one whose words come from a package outside the
handlers (settings, budgets, the store's input checks, API keys, the sidebar,
the shared file library, a chat turn refused for its model). So is text the
server records and a page shows later: an administrator request's result,
why a recurring task's schedule stopped, and why a hosted connection needs
its user again (Settings → Connections).
A redirect that names its outcome with a code (`/login?e=`, and the `?error=`
a failed connection sign-in sends Settings → Connections back with) carries
only the code, and the page words it: fleet's own codes and the standard
OAuth ones each have a sentence, and any other code a vendor sends (a
letter, then letters, digits and underscores, up to 64 characters) is shown
inside a general message; the gateway passes a value of another shape on as
`authorization_failed`. It writes that `?error=` in one function, with only
the codes `mcpOAuthErrors` lists (any other as `authorization_failed`) or a
vendor's code-shaped one. `TestMCPOAuthErrorsWorded` (`internal/webui`)
fails on a string literal holding `?error=` anywhere else in the package,
on an `mcpOAuthError` that list does not hold, and on a listed code
Settings → Connections does not word. `TestLoginErrorCodesWorded` reads the
codes in the package's `/login?e=` string literals and in its calls to the
sign-in handlers' `back` and `fail`, and fails on one the sign-in page does
not word, on such a call with anything but a literal, and on a `/login?`
literal joined to a value or formatted outside those two. Both read string
literals: a URL built another way (`url.Values`, a value from elsewhere) is
not checked.
System-check diagnostics, cost-forecast notes, the usage and adoption reports'
notes, the server statistics' host warnings and the connection tests' details
(Settings → Admin → Providers, and the guardrail test in Features) have a
separate known-message inventory, applied only to those owned fields
(`localizeServerMessage`; a connection test's detail falls back to
`localizeError` for the refusals it passes on, `localizeProbeDetail`). That
inventory reads the `Name`, `Detail`, `Fix` and `Note` fields and the
warnings of the files `collectServerDisplayMessages` lists, and fails on a
message there worded with `internal/plural` ("12 models served"), which no
browser translates: the page words that one from the response's counts
instead, and `unshownDisplayMessages` names it with the reason.
Unknown tool errors and interpolated details remain literal, so a refusal
whose detail is another library's text is worded by fleet instead: a cron
expression the server refuses is described by the chat-schedule store, field
by field (`internal/cron`'s `ParseError` says what it found), never in the
parser's English. Dates, times, numbers, time zone abbreviations and lists
use the selected language at display boundaries, not the browser's own
language: a Spanish page in a German browser shows 24/12/2026, never
24.12.2026, and lists a schedule's days as "lunes, miércoles y viernes".

Browser push notifications translate the fixed task and approval prefixes.
An already registered service worker receives the preference and keeps it
in its own small CacheStorage entry, so it survives tab closure and worker
restarts. Storage denial falls back to the browser language. Selecting a
language does not enable notifications or register a worker.

User-authored chats, project names, prompts, tool results, task names and
uploaded files remain their original content. Selecting a language does not
instruct an AI model to translate its replies. Tool names, option values,
model IDs, URLs, cron expressions and exported protocol/source files retain
their exact machine meaning. Prepared drafts from shipped task templates
and prompt forms are translated before the user submits them.

## Client bundles

A bundle may include `locales/<lang>.json` for any supported non-English language (`es`, `pt`, `de`, `fr`, `it`, `hi`, `bn`, `uk`, `zh`, `ja`, `ko`, `ru`, `ar`, `he`, `pl`, `nl`, `tr`), each a JSON
object mapping the exact English display source to a translated string.
These files are optional and require no manifest field or environment
variable, so older Fleet versions can continue loading the same bundle.

Bundle catalogs supply branding, support copy, prompt cards, form labels,
option display labels, prepared prompt drafts, task templates, connector
metadata, bundle persona labels and skill descriptions. The persona picker
uses capitalized filenames; YAML persona prose remains model context. A missing entry
falls back to the engine translation, then the original text. A bundle
translation wins for its own metadata even when the English source also occurs
in engine UI; it never replaces the engine UI translation. The loader rejects blank messages, invalid
JSON objects and changes to named or numeric interpolation fields. Preserve
such fields, URLs, Markdown links, identifiers and code in translations.

Only the four public branding strings appear in the public `/brand/meta`
projection. Workspace catalogs, including their English source keys, are
served through the member-gated `/client-config` endpoint and its authorized
bootstrap. Never place credentials in display copy or catalogs.

## Maintaining translations

Use `t("English source", [values])` for owned plain UI text and `rich` for a
complete sentence containing React elements. Pass a whole sentence, including
its plural form, so translations can change word order. Values are
interpolated once and React still escapes them. Do not translate arbitrary
API strings or user records merely because their text matches a catalog key.

A fixed vocabulary the interface shows, such as an API enum or a status the
browser works out, goes through a label map rather than reaching the screen as
its English identifier, unless the identifier is itself the name the guides
document (task status codes such as `SCHEDULED`); shared vocabularies live in
`web/src/app/lib/i18n/ownedLabels.ts`. When the value's type is an enum, type
the map by it (`satisfies Record<…, string>`), so a value added to the enum
without a label fails `npm run typecheck`.

Use `bundleText(source, values)` only at a known bundle-owned display boundary:
branding, configured fields, connectors, shipped prompt/task templates, house
categories and bundle persona labels. It checks the active bundle catalog first,
then the engine catalog. `t` and `rich` consult only the engine catalog. Keep raw
option values, connector IDs and user-created content outside these lookups.

Add translations to every non-English catalog under `web/src/app/lib/i18n/` (`es.json`, `pt.json`, `de.json`, `fr.json`, `it.json`, `hi.json`, `bn.json`, `uk.json`, `zh.json`, `ja.json`, `ko.json`, `ru.json`, `ar.json`, `he.json`, `pl.json`, `nl.json`, `tr.json`).
`npm run check:localizations` (also part of web lint) checks source coverage,
catalog parity and interpolation fields. It also fails on English that reaches
the screen without the catalog: JSX text, a string or template literal rendered
as a JSX child (directly or as a branch of `?:`, `??`, `||` or `&&`), and an
enum-like field (`status`, `state`, `kind`, `trigger`, `outcome`, …) rendered as
it was sent. Machine text inside `<code>`, `<pre>`, `<kbd>`, `<Kbd>`, `<samp>`
or `<CodeChip>` is left alone, as are identifiers (text with `_`, `/` or `@`).

The Portuguese catalog is Brazilian Portuguese (see
[Portuguese: a Brazilian catalog with three European rules](#portuguese-a-brazilian-catalog-with-three-european-rules)),
so the check also fails on a `pt.json` value that has, as a whole word (case
ignored), a word only European Portuguese writes: *ficheiro(s)*, *ecrã(s)*,
*utilizador(a/es/as)*, *equipa(s)*, *registo(s)*, *palavra(s)-passe*,
*telemóvel/telemóveis*, *folha(s) de cálculo*, *multimédia*,
*planeamento(s)*, *contentor(es)*, *subtil* (*subtis*, *subtilmente*,
*subtileza*), and any word ending in *-ámos*, the European spelling of a
past tense (*acabámos*, which Brazilian Portuguese writes *acabamos*). It
also fails on "estar a" with an infinitive, the European progressive: a form
of *estar* in a simple tense (*estar*, *está*, *estão*, *estava*, *esteve*,
*estivera*, *estará*, *estaria*, *esteja*, *estivesse*, *estiver*,
*estando*, and the other persons of each but *vós*), then *a*, then a word
ending in *-ar*, *-er* or *-ir* ("está a usar", which Brazilian Portuguese
writes "está usando"). "está a par" passes, and so does "está a seguir" at
the end of a sentence or clause ("O resumo está a seguir."); "está a seguir
o plano" does not. *Equipa* is refused as the verb *equipar* too, which the
catalog does not use; *equipamento* passes. A word both variants use in a
sense of its own (*guardar*, *ligação*, *introduzir*, *falhado*) is not on
the list, so review those by hand. The check reads catalogs only. The
service worker's Portuguese push prefixes (`public/sw.js`) are each pinned
in `serviceWorkerPush.test.ts`, which also fails when `sw.js` gains a
Portuguese prefix the test does not pin, and
`TestServerFallbackMatchesCatalog` (`internal/webui`) requires the
server's fallback branding and page titles to equal `pt.json`'s (and every
other catalog's) translations of the same messages.

Text that is not words in any language, such as a product name (`Git`), a
language's own name (`Español`), an HTTP status code or an id, opts out with
`translate="no"` on its element or any ancestor:
`<span translate="no">{res.status}</span>`. That is the only opt-out. It is
HTML's own marker, so it also keeps a browser's page translation off the text.
Do not use it for words: give those a catalog entry or a label map.

The check reads the source, not types. So it flags a component's own node
prop that has an enum-like name (`{props.trigger}`, where `trigger` is a
menu's button): read it into a local (`const { trigger } = props`) instead of
marking it `translate="no"`, which would also keep the node's text from page
translation. It does not follow a value interpolated into another message,
or text that arrives through a variable or a function's return.

Attributes a person reads or hears are words too, so the check fails on a
string or template literal with words in `title`, `alt`, `placeholder`, the
`aria-*` names, descriptions and values, the `data-tip`, `data-tip-top` and
`data-tip-bottom` tooltips, and `label` on `<option>`, `<optgroup>` and
`<track>`, through the same operators and a `const` of the same file. It also
fails on such a literal passed to a prop that one of our components shows,
as a JSX child or in one of those attributes, itself or through another
component (an approval card's `verb="Runs as"` once read English on a
Spanish page): the check finds those props in each component's definition. A
render inside machine text or `translate="no"` in the component does not
count, so a code block's language name is not words. An example identifier
in a placeholder (`my-server`, a model id) is marked `translate="no"` on its
input, like any other text that is not words. A finding on a prop names the
place the component shows it; where that is an id or an emoji (a connector's
id, an item's emoji icon), mark it `translate="no"` there, once.

The check leaves Flag's registry copies in `web/src/components/ui/` alone:
their text is left to upstream Flag and is not edited here. Where one of them
shows English of its own, the check fails on the use site instead: Flag's
`SheetContent` and `DialogContent` say "Close" to a screen reader unless
given `showCloseButton={false}`, and its copy button and command dialog have
English defaults for `label`, `copiedLabel`, `title` and `description`. Pass
the prop with `t()`, or turn the part off and add our own control
(`CloseButton` with `t("Close")`). The check does not read npm packages:
sonner, behind Flag's `Toaster`, has English defaults of its own (the
region's "Notifications" label and each toast's "Close toast"), so a
`Toaster` mounted one day passes `containerAriaLabel` and
`toastOptions.closeButtonAriaLabel` with `t()`.

Format a date, time or number in the interface language: pass `getLanguage()`
as the locale of `toLocaleString`, `toLocaleDateString`, `toLocaleTimeString`
and every `Intl` formatter, or use `formatNumber`, `formatFixed` and
`formatDate` from `lib/i18n`. A call that names no locale uses the browser's
language, which need not be the page's. Write a list a person reads with
`formatList` (`richList` from `lib/i18n/rich` when its items are React nodes):
each language has its own commas and "and" ("Monday, Wednesday, and Friday",
"lunes, miércoles y viernes", "segunda-feira, quarta-feira e sexta-feira"),
which a ", " join and a translated ", and " get wrong. Two clauses with
subjects of their own are not a list: they are one message
(`"{0}, and {1}."`), which Spanish and Portuguese write with a comma before
"y" and "e". The check fails on a formatter that does not name the
interface language (`getLanguage()` however it is imported, or a constant, a
parameter's default, a property or a binding set from it), on list glue as a
message (`" and "`, `", and "`, `" or "`, `"{0} and {1}"`), on a list cut
before its last item to glue one in (`.slice(0, -1).join(", ")`), and on a
`.join(", ")` rendered as a JSX child outside machine text or
`translate="no"` (identifiers such as tool names keep their commas there).
A formatter whose output code reads back and never shows, such as a time
zone's canonical name or a wall clock's digits, carries a
`// machine-format: <reason>` comment on its line or just above it; the
check also fails on such a marker with no formatter under it.

A count decides the words around it in Spanish and Portuguese: the noun, its
article and adjectives, the participle and the verb ("1 chat compartido
pasará", "2 chats compartidos pasarán"). English often shows only the noun's
"s", so a message written once for every count reads wrong at 1 or at 2
("2 chats compartidos pasará a Solo tú"). So a message with a count is
written twice, whole, and `tCount` (`lib/i18n`) chooses one:
`tCount(n, "1 shared chat will become Only you", "{0} shared chats will
become Only you", [formatNumber(n)])`. The one-form is the message for
exactly 1, in the words that say 1 (`"1 file"`, `"One action…"`, `"Every
minute"`, or the count's placeholder with its singular noun, `"{0}
attachment"`); the other-form is for every other count, 0 and 1.5 included.
Both are string literals at the call, both take the same values, and `{0}`
is n when none are given (a count shown formatted is passed formatted).
`richCount` (`lib/i18n/rich`) does the same for a message whose values are
elements. Their `n === 1` is written once, in `countForm`: English and
Spanish put exactly 1 in the singular, so two forms are enough. A language
that puts other counts there (French 0 and 1.5, Russian 21) or has more
forms would choose in `countForm` with `Intl.PluralRules`, and its one-forms
would show `{0}` rather than a written 1. Such languages ship today: the
French, Russian, Ukrainian, Polish, Arabic and Hebrew catalogs go through
the two-form rule, which is wrong for them ("2 результатов", "2 wyników";
an open issue from QA #2102, FU-87). Brazilian Portuguese, the Portuguese
catalog's language, is one of them too: `Intl.PluralRules("pt")` puts 0
and 1.5 in the singular. `countForm` does not follow it: for Portuguese it
keeps European Portuguese's rule, exactly 1
([Portuguese](#portuguese-a-brazilian-catalog-with-three-european-rules)).

A count's label ("2 chats") is
`tCount(n, "{0} chat", "{0} chats", [formatNumber(n)])`: put it alone or
between separators, never into a sentence whose other words would have to
agree with it. A sentence with two counts has a message for each
combination: the first count chooses with its own comparison and the second
with `tCount`, and the message that still shows the first count carries a
never-one comment naming the branch that leaves out 1 (`if (files === 1)
return …;` then `// never-one: {0} is the files' count; one file returns
above.` over `tCount(folders, "{0} files in 1 folder", "{0} files in {1}
folders", [files, folders])`), or it splits into labels joined with
`" · "`. A one-form numbers its placeholders as its other-form does and
leaves out the ones it does not show (`"1 result for “{1}”"` beside `"{0}
results for “{1}”"`). A choice `tCount` cannot make keeps its own
comparison with a short comment saying why: a zero form ("within a day"),
or a one-form that is another sentence (it names the one thing). A list fills a plural message ("At minutes {0} of every
hour", "on the {0} of each month"), and one o'clock takes the singular
article ("a la 01:30", "à 01:30"), so a time after "at" has a message for
hour 1 (a clock, not a count, so not `tCount`), and each time in a list
carries its own ("a la 01:05 y a las 13:05").

The check fails on a message
whose English puts a placeholder before a plural noun (`"{0} files"`, `"of
{1} chats"`, `"{0} people"`) anywhere but as the other-form of a `tCount` or
`richCount` whose n is the count that placeholder shows (the value names n,
through formatters and the variable it was set from), so `n === 1 ? t("1
file") : t("{0} files", [n])` by hand fails too; on a one-form that does not
match its other-form (the same message, one that still puts n's placeholder
before the plural noun, or one that fills a placeholder the other-form does
not have); on a `tCount` whose messages are not string literals; outside
`lib/i18n`, on `countForm` imported or called, on `tCount` or `richCount`
imported under another name, and on either called through a namespace
(`i18n.tCount(…)`), since the check knows a count's call by its name; on a
count's label filling a placeholder
that has words beside it; and on any message, catalog entry or translation
that hedges a plural (`task(s)`, `tarea(s)`, `cartão(ões)`, `vez/veces`),
whether or not it holds its count: a message that names one thing or
several chooses its words by how many, with `tCount` too
(`tCount(labels.length, "MCP connector enabled ✓", "MCP connectors enabled
✓")`). `http(s)`, schemes such as `http/https` and abbreviations such as
`GB/GBs` pass. A count that
is never 1 there (a fixed option list, a constant, a branch past a
threshold, a second count chosen by a branch around the call) carries a
`// never-one: <reason>` comment (`{/* never-one: <reason> */}` in JSX) on
the call's line or just above it; the check also fails on such a marker
with no counted message under it. The check reads the source, not values: a
count that arrives through a function's return is not caught, so write it
with `tCount` too and pin it with a test at 1 and at 2.

An amount agrees like a count, though English shows nothing: a participle or
an adjective after it is plural in Spanish and Portuguese ("{0} used", "{0}
usados"; "{0} available", "{0} disponibles"), so one byte read "1 B usados"
and one token "1 incluidos". English has no plural noun there for the check
to see, so it reads the translations: a placeholder followed by a plural
participle (`-ados`, `-idos`, `-adas`, `-idas` and the irregular ones,
`puestos`, `hechos`, `feitos`, …) or one of the plural adjectives it lists
(`disponibles`, `libres`, `inactivos`, `visibles`, `recurrentes`,
`anteriores`, `disponíveis`, `indisponíveis`, `livres`, …), past a unit's
symbol (`"{0} MB usados"`, `"{0} GiB libres"`) and a "de" phrase naming
what it is of (`"{0} de intercambio usados"`), is a count, and the message
needs its one-form like any other. In a part of a whole (`"{0} de {1}
usados"`, `"{0} of {1} selected"`) the word agrees with the first amount,
the part, so the part is the count that chooses. A placeholder whose value
is not an amount (a name, `"{0} disponibles"` for a model's label) passes.
A one-form whose translation still says the plural word fails too, whether
its amount is a placeholder or written out: `tCount(bytes, "1 B used", …)`
translated "1 B usados" is refused.

The server's messages (`backend-messages.json`,
`server-display-messages.json`) write an amount of 1 as a message of its
own with the literal 1, as they write a count's one-form (the System
check's `"%s: %.1f%% used, 1 B free"` beside `"…, %s free"`). So the check
reads each translation of a server message whose English puts an amount
before "used", "free", "available", "pending", … the other way round: the
word after its placeholder must be plural (`"{2} libres"`), and after its
written 1 singular. Whether a `%d` amount there can be 1 is the Go side's
to say: `"input queue is full (%d pending)"` writes a constant cap of 20.

Which amount is 1 follows how it is written, not its value. Spanish (RAE,
*Ortografía*, "escritura con cifras") and European Portuguese
(Ciberdúvidas, "1,5 milhões") put a noun or a participle after a number
written with decimals in the plural ("1,5 millones", "1,0 KB usados");
only a bare 1 takes the singular. Brazilian Portuguese, the Portuguese
catalog's language, agrees with the integer part ("1,5 milhão"), as
`Intl.PluralRules("pt")` does; the one-forms keep the European rule for
Portuguese too, so a Portuguese page reads "1,0 KB utilizados"
([Portuguese](#portuguese-a-brazilian-catalog-with-three-european-rules)).
So an amount's one-form is chosen by the amount in its smallest unit,
`tCount(bytes, "1 B used", "{0} used", [formatBytes(bytes)])`:
`formatBytes` (`chat/ui/formatters.ts`, `settings/admin/lib.ts`,
`orchestrator/logTimeline.ts`) writes every unit above a byte with
decimals below 10 ("1.0 KB", "1.00 GB"), so a bare 1 is one byte and
nothing else, which `formatters.test.ts` pins for all three.
`formatFileSize` (`shared/lib/format.ts`) is not one of them: it writes a
size shown alone (a file's, an upload limit's) as short as it reads, so
1024 bytes is a bare "1 KB", and it never fills a message whose one-form
bytes choose (`formatters.test.ts` reads every `tCount` and `richCount`
with a "1 B" one-form for it). A count of
tokens is a count (`tCount(tokens, "1 included", "{0} included")`, even
shown shortened as "2 M"). Credits are written with two decimals ("1,00
créditos"), always plural, and carry a never-one marker saying so; a
formatter that writes a bare whole number above the smallest unit (a whole
"1 KB", "1 crédito") would need its own one-form.

A sentence is one message, however many values or elements it holds. Built
from pieces (`t("Owner:")` + a name + `t(". Only the owner can edit…")`, or
`t("Stop sharing with")` + a badge), it keeps English word order and
agreement, which Spanish and Portuguese need to change ("¿Dejar de compartir
con {0}?"). Put each value or element in a placeholder of the whole message,
with `rich` for elements (`rich("{0} is shared with {1}, and you’re not in
that team…", <strong>…</strong>, <strong>…</strong>)`), and choose between
whole messages rather than gluing an optional clause on (`" and holds the API
key you provide"`). A count and the words after it are one counted message
(`"1 shared by your team"`, `"{0} shared by your team"`), never
`{count} {t("shared by your team")}`. Words of the message that need an
element of their own, such as a word in bold or a button, are a wrap slot:
`rich("…reads them in {0:every} chat…", (words) => <strong>{words}</strong>)`
calls the function with the language's own words for the slot ("{0:todos}
los chats"), keeping the slot number; `t` does not fill one. A component
whose element is a compact inline box, such as a name chip, sets
`keepsPunctuation = true` on itself, and `rich` then holds the punctuation a
translation puts right after it (`"{0}?"`, `"{1}, so"`) in one no-wrap span
with it, so a "?" never starts a line alone in any browser. A heading beside
a sentence, or labels between `" · "` separators, are not pieces of one
sentence. The check fails on a message shaped like a piece: one that starts
with `,`, `;`, `.`, `:` or `)`, or with a dash and a lowercase word; one that
ends on `(`, an opening quote or `[`; a lone function word (`"of"`,
`"the"`); a message that starts after a leading space with a word that
continues a sentence (`" and …"`, `" is …"`) or ends before a trailing space
on one that needs more (`"… with "`). It also fails on a message that starts
or ends with such a word (`"Shared with"`, `"or pick a different model"`, a
`" · "` label such as `"· last by"`) where other words are beside it on that
side: in its JSX element (text, a value or another element, also across a
phrase element such as `<strong>` that holds only the message), in a `+`
with other text, or as a value of another message; on a message that starts
in lowercase right after a value in its element; on two or more messages
with other words between them in one element; on a message in a template
literal that has words of its own (`` `${t("Delete")} ${title}?` ``); and on
a wrap slot given to `t`. A message that is complete on its own where the
check cannot tell, such as a screen-reader label after the visible one
(`", account menu"`), carries a `// whole-message: <reason>` comment
(`{/* whole-message: <reason> */}` in JSX), its reason in a few words, on
its line or just above it, or above the JSX expression that shows it. A
marker covers one finding; the check fails on a marker without a reason and
on one with nothing under it that it would refuse. It reads the source, not
values: a piece returned by a function, a verb passed into another message
(`t("{0} task {1}", [t("Delete"), …])`) or a sentence split across sibling
elements (a button, then `"or drag files here"` in the next span) is not
caught, so write those as whole messages too and pin them with a test in
each language.

Quote marks belong to the language. English quotes a title, a name or a
search with “ ” (“Q3”); Spanish writes « » («Q3»), the first choice of the
Real Academia Española, with “ ” only for a quote inside one («la plantilla
“Q3”»). The Portuguese catalog writes « » too, which is the norm in
Portugal; Brazilian Portuguese, the catalog's language, quotes with “ ”
([Portuguese](#portuguese-a-brazilian-catalog-with-three-european-rules)).
A message that
quotes a value writes the quotes in the message, so each translation writes
its own: `t("Share “{0}”", [title])`, translated `"Compartir «{0}»"`;
with `rich`, the quotes stay in the message and the element holds the value
(`rich("Are you sure you want to delete “{0}”?", <strong>{title}</strong>)`).
That keeps the sentence whole, so a translation can also move the name or
drop the quotes where its grammar names the thing another way. A quoted
value that no message holds (a label such as a log step's search, a chip,
the names in a list) goes through `quoted(value)` from `lib/i18n`, whose
message is `"“{0}”"`, translated `"«{0}»"`. So does one quoted name that
fills many messages, some of them shared with uses that do not quote it:
the dialog that moves, archives or deletes a chat fills twelve messages
with the chat's title, and its `"Delete {0}?"` is also the heading of the
project dialogs, which name a project unquoted. Quote marks glued around a
value in code (`` `“${title}”` ``, `“{title}”` or `&quot;{title}&quot;` in
JSX, `"“" + title`) reached Spanish and Portuguese pages as English quotes (QA #2102),
and so did a translation that kept them. The check fails on a translation
that quotes with “ ” or ‘ ’ outside « », on one that wraps a placeholder in
straight quotes (`"{0}"`, `'{0}'`), and on quote marks glued around a value
in a template literal, in JSX text or with `+`, outside machine text,
`translate="no"` and a `console.*` argument. Straight quotes around words
are code in a message (a JSON key, an option value such as `"archive"`)
and pass, and so does an attribute's value in a selector or markup
(`` `[data-id="${id}"]` ``). Code that quotes a machine value something
reads as it is (a template's id in a prompt the assistant receives, a
tool's argument) carries a `// literal-quote: <reason>` comment on the
quoted value's line or just above it (in JSX, above the child that shows
it), at the `t()` call for a message whose translations keep straight
quotes. A marker covers one
finding, and the check fails on one without a reason or with nothing under
it. A Go `%q` value arrives in a server message in Go's straight quotes
(`"big.mov"`). `localizeError` and `localizeServerMessage` quote a plain one
again in the interface language's marks (`«big.mov»`, as the browser's own
upload check quotes it), in every server message template with a `%q`
value. One with Go's escapes (`"say \"hi\".txt"`), whose escapes show what
the string holds, a rune, a list, a value that holds « or », and one
written as `key="value"` stay as the server sent them. Only a `%q` field
is quoted again, so a Go message that names a value a person reads prints
it with `%q`, not as a string quoted by hand and printed with `%s`: that
value kept Go's quotes beside the translated ones (an approval refusal read
«recipients», no "to").

A word that describes a thing, such as a state, a badge, a filter or the
heading of a list, takes that thing's gender and number in Spanish and
Portuguese: a patrol ("patrulla", "patrulha") is "activa" / "ativa", a
chat "activo" / "ativo", a list of archived chats "Archivados" /
"Arquivados". English uses one word for all of them, and the catalogs are
keyed by the English, so a word shared by things of different genders
reads wrong for some of them (Admin → Chats once called a patrol "ACTIVO",
the tasks' word). Where one English word needs different words for
different things, each message names its thing after `\u0004`:
`t("active\u0004patrol")`, `t("Archived\u0004chats")`. That is the
character gettext uses for its context mark, but here the context comes
after the English and the catalogs stay JSON, so this is not a `.po`
format. English shows the text before the mark, so it does not change;
the catalogs translate each pair (`"active\u0004patrol": "activa"`). Name
the thing as the interface does, in the singular for one thing and the
plural for a list or a filter of several (`Pinned\u0004memory` on a
memory's badge, `Pinned\u0004memories` on the filter), and not its
gender: one noun can have different genders in the two languages
("recuerdo" is masculine, "memória" feminine). `runStateLabel(state,
noun)` and `RunStatusChip`'s `noun` take `"task"`, `"run"` or `"patrol"`
for a status. A message that is a sentence or a phrase ("Shared with
workspace", "Turn it on") already has its noun and needs no mark; the
switch states "On" and "Off" stay the one pair "Activado" /
"Desactivado" ("Ativado" / "Desativado") wherever a switch or a filter
shows them, and "Done" stays the finishing button's "Listo" /
"Concluído".

Once a word is translated per noun, the engine catalog has no entry for
it without one. `bundleText()` falls back to the engine catalog, so a
client bundle that showed such a word on its own ("Default", "Active",
"All", "None", …) and relied on the engine's translation now shows the
English; the bundle translates it in its own catalog.

The check fails on:

- a message used without a noun where the catalogs translate its word per
  noun, in any case and after a `" · "` (`t("Active")`, `t("active")` or
  `t(" · active")` beside `"Active\u0004skill"`), so a new place that
  shows the word chooses its noun; and on the catalogs keeping an entry
  without a noun for such a word;
- a noun that `NOUNS` in `web/tools/check-localizations.cjs` does not know.
  Each entry says the gender and number of the Spanish and Portuguese
  word, so add one there with the first message that names it;
- a translation whose word that agrees (past "no", "siempre", an
  article, …) ends in the other gender's or number's ending
  (`"active\u0004patrol": "activo"`). A phrase that starts with a
  preposition ("en pausa", "sin título") or with a noun followed by its
  own participle ("alerta enviada") agrees with nothing and passes;
- one describing word shown alone on a badge, a chip or a tag
  (`<ConnBadge>`, `<StatusChip>`, `<Pill>`, `<ResultTag>`, …), in an
  `<option>`, or as the `label` of an option (`{ value, label }` or
  `{ id, label }` in an array), without a noun, when its Spanish or
  Portuguese ends like a word that agrees. "Describing" is a participle
  ("Pinned", "Hidden") or one of the adjectives and pronouns listed in
  the check ("Active", "All", "Mine", "Default", "Custom", …); a noun
  ("Patrol", "Week") names its own thing and passes.

It reads the catalogs and those places, not the screen: a describing
word shown elsewhere (in a sentence-like span, a field's label, a
toast), or one the list does not name, has no pairs until someone adds
them, so its first use for a thing of another gender is not caught.
When a shared word (a state, `Active`, `Default`, `Shared`) is shown
about a new thing, check its translation for that thing, and give it a
noun if it differs. `src/app/lib/i18n/nounAgreement.test.tsx` pins each
place that shows such a word and its words in each language.

Go's `TestCoreMetadataLocalizations`
covers the built-in catalog, skills and default bundle. When HTTP errors
change, run `cd web && npm run gen:localizations` to regenerate the known
message inventory, then translate the new entries. `TestBackendErrorCatalog`
rejects a stale inventory; it does not change the API's English error contract.

A server message with a count is written in Go once for 1 and once for
more, with the literal 1 in its one-form (`if n == 1 { "1 task already
exists: %s" } else { "%d tasks already exist: %s" }`), so the inventory
holds a message for each and Spanish and Portuguese translate each in words
that agree with it ("Ya existe 1 tarea", "Ya existen 2 tareas"). English
that no browser translates (operator CLI output, logs, the model's tool
results) writes its counted words with `internal/plural` ("1 task", "2
tasks"; "was" or "were"). `npm run check:localizations` fails on a server
message, or its translation, that hedges a plural (`task(s)`, `tarea(s)`,
`vez/veces`), and `TestNoHedgedPluralsInGoStrings` (`scripts/`) on such a
hedge in any Go string literal outside tests, except the few its allowlist
names with a reason (JavaScript source the Playwright runner sends);
an entry no literal uses fails too. `http(s)` is a scheme and passes.

The same holds outside Go. The shell scripts print their counts with
`scripts/lib/plural.sh` (`plural 1 commit` is "1 commit", `plural 2 entry
entries` is "2 entries"; `plural_word "$n" looks look` picks a verb), and
Python, the workflows' inline steps and the JavaScript tools use a
conditional or a small helper of their own. `TestNoHedgedPluralsInScripts`
(`scripts/`) reads every tracked shell script, Python file, Makefile,
workflow and composite action, jq program, Helm template, and JavaScript or
TypeScript file outside `web/src` (testdata and `*.spec.*`/`*.test.*` files
excepted), and fails on a line that hedges a plural. A line that is only a
comment is not read, except inside a shell here-document, whose lines are
text. Code that matches (Python's `float(s)`) goes on its allowlist with a
reason, as in the Go check.

The inventory (`web/src/app/lib/i18n/backend-messages.json`) is every
message the handlers in `internal/httpapi`, `internal/sched/handlers` and
`internal/webui` build (as a writer's argument, as the `"error"` of a JSON
body or as a turn failure's message, from a literal or a package constant,
or as an administrator request's result line through `adminResult`, which
Settings → Admin → Chats shows after "Done:" or "Failed:"),
plus the errors they answer with `err.Error()` from other packages: a
sentinel or error type a handler branches on with `errors.Is` / `errors.As`
before answering its text, directly or through a predicate of its package
(`case isAdminChatRefusal(err):`, including a list of sentinels it ranges
over; followed automatically, with the sentinel's `%w` wraps), every
`store.InputError`, and the validators listed in
`verbatimSources` in `scripts/check_localizations_test.go`. A handler that
starts answering a new validator's text as it is adds that validator there.
Text a server records and a page shows later is listed there too, built
through a named helper the entry reads, so a new sentence cannot skip the
inventory: the store's `adminResult` (requests that expired or were
interrupted, and a message the chat refused) and `parkReason`
(`recurrence_parked_reason`, why a recurring task's schedule stopped, which
the Operations Center shows). A value in such a sentence is a name or a
count only; English filler in its place ("a required connector") is
written as a sentence of its own. A reason quoting a prompt's EXECUTION
REQUIREMENTS error (`"%v. Every occurrence would dead-letter…"`) has that
error's validators (`ParseExecutionRequirements` and the functions it
calls) listed too, so the whole reason reads in one language. A reason an
administrator typed (pausing a task's schedule, the dead-task sweep) shows
as typed.
Why a hosted connection needs its user again (`status_detail`, shown under
the connection in Settings → Connections, such as "signed out — reconnect
to use") is written in three packages (the store, `internal/mcpoauth` and
the agent's mount), so its helper has a package of its own:
`internal/connstatus`. Every writer of the column takes a
`connstatus.Detail`, which only `connstatus.Detailf` makes, and the
inventory reads the format of every `Detailf` call in `internal` and
`cmd`, `internal/connstatus` included (`check_connection_status_test.go`).
It fails on a format that is not a literal or a constant, on a verb other
than `%d` (a number; `%%` for a percent sign), since a name or an error's
text would show untranslated inside the sentence, and on `Detailf` used
other than as a direct call. The store writes a reason into the column in
one statement, `setRemoteMCPStatus`, which binds the `Detail` it takes.
`TestConnectionStatusDetailWrites` fails on any other mention of the column
in a Go string or a migration (outside tests and the frozen `sql/legacy`)
unless it sets the column to `''` or is a read listed in its
`statusDetailReads`; a new read is added there once reviewed. A new row
takes the column's default, the empty string. A row keeps the English it
was written in, and the inventory holds only the words the code writes
now, so a row written before a reason's words change shows the old words
in English until the connection is signed in again: change one only with
that in mind.
That list is where the line is drawn: log lines, CLI output and API-only
validation no form sends (task loop and worktree settings, retry policies)
stay English, and so does text recorded
in a transcript (a reply that says which model failed). In the browser, read
a failed response with `responseErrorText` and show a caught error with
`errorMessage`; both translate. `src/app/serverErrorText.test.ts` checks the
source by pattern: it fails on a `.text()` read it does not list, on an
`instanceof Error ? x.message` choice outside `localizeError`, and on a
caught error's `.message` put straight into state or a toast. A capture that
holds an error or another message (`%w`, `%v`, or a `%s` of `err.Error()` or
`fmt.Sprintf`) is translated too when it is itself a known message, so a
wrapper's words and the reason inside it read in one language; a name, a
`%q` value or an ID stays as it is (a plain `%q` value only takes the
language's quote marks, above), and so does a tool's error unless its
words happen to read as a Fleet message. Inside a capture, a template that
starts with a value counts only when that value is one token (a setting key)
or a known message itself, so a library's text that ends like a Fleet
message is not half-translated; the server-display inventory never
translates captures.

## Portuguese: a Brazilian catalog with three European rules

The Portuguese catalog (`pt.json`) has been Brazilian Portuguese (pt-BR)
since #2463, and `formatNumber`, `formatDate` and `formatList` format for
`"pt"`, which `Intl` reads as Brazilian Portuguese ("20.000"). Every
Portuguese tag (`pt-BR`, `pt-PT`, `pt-AO`, …) selects that catalog, and its
pages declare `lang="pt"`. Three rules in the code still follow European
Portuguese (pt-PT), which the catalog mostly followed before #2463. Moving
any of them to Brazilian usage is an open choice from QA #2102, and each is
work of its own in the code, the check, the catalogs and their tests:

- **Which count is singular.** `countForm` (`lib/i18n`) gives the one-form
  to exactly 1, as `Intl.PluralRules("pt-PT")` does.
  `Intl.PluralRules("pt")` and `Intl.PluralRules("pt-BR")` say "one" for
  every number whose integer part is 0 or 1: 0, 0.5, 1.5, and 1 written
  with decimals. So a Portuguese page reads "0 resultados" and "1,5
  resultados". Following pt-BR needs a `countForm` that chooses by the
  interface language's plural rules, the same work the French, Russian and
  other catalogs above need (FU-87), so it waits on that. Then every
  one-form that writes 1 (about 170 of them, such as "1 result") would show
  `{0}` instead, and since the check refuses a translation whose
  placeholders differ from its message's, each changes in the source and in
  all 17 catalogs.
- **An amount written with decimals.** This does not follow from the count
  rule. An amount's form is chosen by its smallest unit
  (`tCount(bytes, "1 B used", "{0} used", …)`): 1024 bytes are "other"
  under any rule and read "1,0 KB utilizados". Credits, costs and
  percentage points, always written with decimals ("1,00 créditos"), take
  the plural form under a never-one comment (`credits.ts`, `modelCost.ts`,
  `usageBars.ts`, `analytics/page.tsx`). Brazilian Portuguese agrees with
  the integer part ("1,5 milhão", "1,0 KB utilizado"). Following it means
  choosing those forms by the number as shown instead of the smallest
  unit, and giving each never-one site a one-form.
- **Quote marks.** 150 Portuguese entries quote with « », `quoted()`'s
  `"«{0}»"` among them, and the check requires « » for Portuguese as it does
  for Spanish (`curlyOutsideGuillemets`, for each language in
  `ROMANCE_LANGUAGES`, in `tools/check-localizations.cjs`). #2463 kept
  them because that check and `quotes.test.tsx` required them. Brazilian
  Portuguese quotes with “ ” (‘ ’ inside). To move, those entries change to
  “ ”, and the « » rule needs a language set of its own:
  `ROMANCE_LANGUAGES` also chooses the catalogs the noun-gender (`NOUNS`)
  and amount checks read, which Portuguese stays in. The tests that read
  « » on Portuguese pages (`quotes.test.tsx`, `search.spec.ts`, …) change
  too.

`tCount.test.tsx` pins the first rule against `Intl.PluralRules`, so a
change to `countForm` or to the platform's Portuguese plural rules fails
there until this section is updated.

## Three-tier localization policy

To keep all 18 languages consistent without maintaining drifting partial subsets:

1. **Product UI & server-facing messages — all 18 languages.** Every interface
   catalog (`web/src/app/lib/i18n/*.json`), localized server error/display
   message, push notification prefix, and `/help` chrome stays complete across
   all 18 languages and is gated mechanically by `npm run check:localizations`
   and the Go message-catalog tests.
2. **Top-level GitHub READMEs — all 18 languages.** `README.md` and
   `docs/i18n/README.<lang>.md` cover all 18 languages as short repo landing
   pages without bloating the binary or SPA bundle.
3. **Long-form user guides (`/help` and the `fleet-guide` skill) — canonical
   English only.** Only `internal/clientconfig/builtin_skills/fleet-guide/{chat,operations-center}.md`
   (synced to `web/src/app/help/guides/` by `make sync-guides`) exist; partial
   per-locale guide forks are forbidden and rejected by
   `scripts/check_guides_sync_test.go`. Every `/help/<slug>` page opens with a
   localized note encouraging users to talk to the assistant directly in Chat
   instead of reading through the reference manual — and on non-English
   locales, explicitly noting in the user's language that the guide is in
   English and the assistant will search the guides and translate the answer
   for them. `/help` keeps localized chrome in all 18 languages, wraps the
   English guide body and section links in `lang="en" dir="ltr"` so RTL locales
   (`ar`, `he`) render cleanly, and `fleet-guide/SKILL.md` instructs the
   assistant to read the English guides and answer in the user's language. See
   [USER-GUIDES.md](USER-GUIDES.md).

Browser tests cover language switching, narrow layouts, persistence, blocked
storage, unchanged user content, and non-English/RTL `/help` behavior. Run the
full web and Go gates before submitting changes.
