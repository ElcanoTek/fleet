// Fleet service worker (#292): renders Web Push notifications while the tab
// is backgrounded or closed. Payloads are low-detail by design — the server
// sends only { title, body?, url? } (see internal/webpush); anything else is
// ignored. Registered on demand from the Browser notifications switch
// (Settings → General).

// Take effect at once, and take control of the Fleet tabs that were already
// open when this worker activated (the settings tab that turned notifications
// on is one): a notification click can only navigate a tab this worker
// controls. The worker has no fetch handler, so controlling a page changes
// nothing else about it.
self.addEventListener("install", () => {
  self.skipWaiting();
});

self.addEventListener("activate", (event) => {
  event.waitUntil(self.clients.claim());
});

// A display preference only. CacheStorage survives worker restarts, including
// notifications received after every tab has closed. No API response is cached.
const LANGUAGE_CACHE = "fleet-display-language";
const LANGUAGE_URL = "/__fleet_display_language";
const supportedLanguage = (value) => {
  const raw = typeof value === "string" ? value.trim().toLowerCase().split(/[-_]/)[0] : "";
  const base = raw === "iw" ? "he" : raw;
  return ["en", "es", "pt", "de", "fr", "it", "hi", "bn", "uk", "zh", "ja", "ko", "ru", "ar", "he", "pl", "nl", "tr"].includes(base) ? base : null;
};
let displayLanguage;
self.addEventListener("message", (event) => {
  if (event.origin !== self.location.origin) return;
  if (event.data?.type !== "fleet-language") return;
  const language = supportedLanguage(event.data.language);
  if (!language) return;
  displayLanguage = language;
  event.waitUntil((async () => {
    try {
      const cache = await self.caches.open(LANGUAGE_CACHE);
      await cache.put(LANGUAGE_URL, new Response(language));
    } catch { /* Storage denial must not prevent notifications. */ }
  })());
});

async function notificationLanguage() {
  if (displayLanguage) return displayLanguage;
  try {
    const cache = await self.caches.open(LANGUAGE_CACHE);
    const saved = await cache.match(LANGUAGE_URL);
    displayLanguage = supportedLanguage(await saved?.text());
  } catch { /* Fall back to the browser when storage is unavailable. */ }
  if (displayLanguage) return displayLanguage;
  if (Array.isArray(self.navigator?.languages)) {
    for (const candidate of self.navigator.languages) {
      const matched = supportedLanguage(candidate);
      if (matched) return matched;
    }
  }
  return supportedLanguage(self.navigator?.language) || "en";
}

// These are the fixed prefixes emitted by internal/webpush. The suffix can
// contain a task name or tool identifier and is always retained verbatim.
const notificationPrefixes = {
  es: {
    "✓ Task complete: ": "✓ Tarea completada: ",
    "✗ Task failed: ": "✗ Tarea fallida: ",
    "⚠ Blocked: ": "⚠ Bloqueada: ",
    "⚠ Budget alert: ": "⚠ Alerta de presupuesto: ",
    "✎ Progress note: ": "✎ Nota de progreso: ",
    "⏸ Waiting for your answer: ": "⏸ Esperando tu respuesta: ",
    "⚠ Approval needed: ": "⚠ Se necesita aprobación: ",
    "✗ Not applied: ": "✗ No aplicado: ",
    "✓ Done: ": "✓ Hecho: ",
    "⏸ Waiting for you: the chat did not continue on its own": "⏸ Esperando tu respuesta: el chat no continuó automáticamente",
  },
  pt: {
    "✓ Task complete: ": "✓ Tarefa concluída: ",
    "✗ Task failed: ": "✗ Tarefa falhada: ",
    "⚠ Blocked: ": "⚠ Bloqueada: ",
    "⚠ Budget alert: ": "⚠ Alerta de orçamento: ",
    "✎ Progress note: ": "✎ Nota de progresso: ",
    "⏸ Waiting for your answer: ": "⏸ A aguardar a sua resposta: ",
    "⚠ Approval needed: ": "⚠ É necessária aprovação: ",
    "✗ Not applied: ": "✗ Não aplicado: ",
    "✓ Done: ": "✓ Concluído: ",
    "⏸ Waiting for you: the chat did not continue on its own": "⏸ A aguardar a sua resposta: a conversa não continuou automaticamente",
  },
  de: {
    "✓ Task complete: ": "✓ Aufgabe abgeschlossen: ",
    "✗ Task failed: ": "✗ Aufgabe fehlgeschlagen: ",
    "⚠ Blocked: ": "⚠ Blockiert: ",
    "⚠ Budget alert: ": "⚠ Budgetwarnung: ",
    "✎ Progress note: ": "✎ Fortschrittsnotiz: ",
    "⏸ Waiting for your answer: ": "⏸ Warten auf Ihre Antwort: ",
    "⚠ Approval needed: ": "⚠ Genehmigung erforderlich: ",
    "✗ Not applied: ": "✗ Nicht angewendet: ",
    "✓ Done: ": "✓ Erledigt: ",
    "⏸ Waiting for you: the chat did not continue on its own": "⏸ Warten auf Sie: Der Chat wurde nicht automatisch fortgesetzt",
  },
  fr: {
    "✓ Task complete: ": "✓ Tâche terminée : ",
    "✗ Task failed: ": "✗ Échec de la tâche : ",
    "⚠ Blocked: ": "⚠ Bloqué : ",
    "⚠ Budget alert: ": "⚠ Alerte de budget : ",
    "✎ Progress note: ": "✎ Note d’avancement : ",
    "⏸ Waiting for your answer: ": "⏸ En attente de votre réponse : ",
    "⚠ Approval needed: ": "⚠ Approbation requise : ",
    "✗ Not applied: ": "✗ Non appliqué : ",
    "✓ Done: ": "✓ Terminé : ",
    "⏸ Waiting for you: the chat did not continue on its own": "⏸ En attente de votre réponse : le chat ne s’est pas poursuivi automatiquement",
  },
  it: {
    "✓ Task complete: ": "✓ Attività completata: ",
    "✗ Task failed: ": "✗ Attività non riuscita: ",
    "⚠ Blocked: ": "⚠ Bloccata: ",
    "⚠ Budget alert: ": "⚠ Avviso di budget: ",
    "✎ Progress note: ": "✎ Nota di avanzamento: ",
    "⏸ Waiting for your answer: ": "⏸ In attesa della tua risposta: ",
    "⚠ Approval needed: ": "⚠ Approvazione richiesta: ",
    "✗ Not applied: ": "✗ Non applicato: ",
    "✓ Done: ": "✓ Fatto: ",
    "⏸ Waiting for you: the chat did not continue on its own": "⏸ In attesa della tua risposta: la chat non è proseguita automaticamente",
  },
  hi: {
    "✓ Task complete: ": "✓ कार्य पूर्ण: ",
    "✗ Task failed: ": "✗ कार्य विफल: ",
    "⚠ Blocked: ": "⚠ अवरुद्ध: ",
    "⚠ Budget alert: ": "⚠ बजट चेतावनी: ",
    "✎ Progress note: ": "✎ प्रगति नोट: ",
    "⏸ Waiting for your answer: ": "⏸ आपके उत्तर की प्रतीक्षा में: ",
    "⚠ Approval needed: ": "⚠ स्वीकृति आवश्यक: ",
    "✗ Not applied: ": "✗ लागू नहीं किया गया: ",
    "✓ Done: ": "✓ पूर्ण: ",
    "⏸ Waiting for you: the chat did not continue on its own": "⏸ आपकी प्रतीक्षा में: चैट स्वतः आगे नहीं बढ़ी",
  },
  bn: {
    "✓ Task complete: ": "✓ কাজ সম্পন্ন: ",
    "✗ Task failed: ": "✗ কাজ ব্যর্থ: ",
    "⚠ Blocked: ": "⚠ অবরুদ্ধ: ",
    "⚠ Budget alert: ": "⚠ বাজেট সতর্কতা: ",
    "✎ Progress note: ": "✎ অগ্রগতির নোট: ",
    "⏸ Waiting for your answer: ": "⏸ আপনার উত্তরের অপেক্ষায়: ",
    "⚠ Approval needed: ": "⚠ অনুমোদন প্রয়োজন: ",
    "✗ Not applied: ": "✗ প্রয়োগ করা হয়নি: ",
    "✓ Done: ": "✓ সম্পন্ন: ",
    "⏸ Waiting for you: the chat did not continue on its own": "⏸ আপনার অপেক্ষায়: চ্যাট নিজে থেকে এগিয়ে যায়নি",
  },
  uk: {
    "✓ Task complete: ": "✓ Завдання виконано: ",
    "✗ Task failed: ": "✗ Помилка завдання: ",
    "⚠ Blocked: ": "⚠ Заблоковано: ",
    "⚠ Budget alert: ": "⚠ Попередження про бюджет: ",
    "✎ Progress note: ": "✎ Нотатка про перебіг: ",
    "⏸ Waiting for your answer: ": "⏸ Очікування вашої відповіді: ",
    "⚠ Approval needed: ": "⚠ Потрібне підтвердження: ",
    "✗ Not applied: ": "✗ Не застосовано: ",
    "✓ Done: ": "✓ Готово: ",
    "⏸ Waiting for you: the chat did not continue on its own": "⏸ Очікування на вас: чат не продовжився автоматично",
  },
  zh: {
    "✓ Task complete: ": "✓ 任务已完成：",
    "✗ Task failed: ": "✗ 任务失败：",
    "⚠ Blocked: ": "⚠ 已阻塞：",
    "⚠ Budget alert: ": "⚠ 预算提醒：",
    "✎ Progress note: ": "✎ 进度说明：",
    "⏸ Waiting for your answer: ": "⏸ 等待您的回复：",
    "⚠ Approval needed: ": "⚠ 需要审批：",
    "✗ Not applied: ": "✗ 未应用：",
    "✓ Done: ": "✓ 完成：",
    "⏸ Waiting for you: the chat did not continue on its own": "⏸ 等待您操作：对话未能自动继续",
  },
  ja: {
    "✓ Task complete: ": "✓ タスク完了：",
    "✗ Task failed: ": "✗ タスク失敗：",
    "⚠ Blocked: ": "⚠ ブロック中：",
    "⚠ Budget alert: ": "⚠ 予算アラート：",
    "✎ Progress note: ": "✎ 進捗メモ：",
    "⏸ Waiting for your answer: ": "⏸ 回答をお待ちしています：",
    "⚠ Approval needed: ": "⚠ 承認が必要です：",
    "✗ Not applied: ": "✗ 未適用：",
    "✓ Done: ": "✓ 完了：",
    "⏸ Waiting for you: the chat did not continue on its own": "⏸ 応答待ち：チャットが自動で続行されませんでした",
  },
  ko: {
    "✓ Task complete: ": "✓ 작업 완료: ",
    "✗ Task failed: ": "✗ 작업 실패: ",
    "⚠ Blocked: ": "⚠ 차단됨: ",
    "⚠ Budget alert: ": "⚠ 예산 알림: ",
    "✎ Progress note: ": "✎ 진행 메모: ",
    "⏸ Waiting for your answer: ": "⏸ 답변을 기다리는 중: ",
    "⚠ Approval needed: ": "⚠ 승인 필요: ",
    "✗ Not applied: ": "✗ 적용되지 않음: ",
    "✓ Done: ": "✓ 완료: ",
    "⏸ Waiting for you: the chat did not continue on its own": "⏸ 응답 대기 중: 채팅이 자동으로 계속되지 않았습니다",
  },
  ru: {
    "✓ Task complete: ": "✓ Задача выполнена: ",
    "✗ Task failed: ": "✗ Ошибка задачи: ",
    "⚠ Blocked: ": "⚠ Заблокировано: ",
    "⚠ Budget alert: ": "⚠ Предупреждение о бюджете: ",
    "✎ Progress note: ": "✎ Заметка о ходе работы: ",
    "⏸ Waiting for your answer: ": "⏸ Ожидание вашего ответа: ",
    "⚠ Approval needed: ": "⚠ Требуется подтверждение: ",
    "✗ Not applied: ": "✗ Не применено: ",
    "✓ Done: ": "✓ Готово: ",
    "⏸ Waiting for you: the chat did not continue on its own": "⏸ Ожидание ответа: чат не продолжился автоматически",
  },
  ar: {
    "✓ Task complete: ": "✓ اكتملت المهمة: ",
    "✗ Task failed: ": "✗ فشلت المهمة: ",
    "⚠ Blocked: ": "⚠ محجوب: ",
    "⚠ Budget alert: ": "⚠ تنبيه الميزانية: ",
    "✎ Progress note: ": "✎ ملاحظة التقدم: ",
    "⏸ Waiting for your answer: ": "⏸ بانتظار إجابتك: ",
    "⚠ Approval needed: ": "⚠ يلزم الاعتماد: ",
    "✗ Not applied: ": "✗ لم يُطبَّق: ",
    "✓ Done: ": "✓ تم: ",
    "⏸ Waiting for you: the chat did not continue on its own": "⏸ بانتظارك: لم تستمر المحادثة تلقائياً",
  },
  he: {
    "✓ Task complete: ": "✓ המשימה הושלמה: ",
    "✗ Task failed: ": "✗ המשימה נכשלה: ",
    "⚠ Blocked: ": "⚠ חסום: ",
    "⚠ Budget alert: ": "⚠ התראת תקציב: ",
    "✎ Progress note: ": "✎ הערת התקדמות: ",
    "⏸ Waiting for your answer: ": "⏸ ממתין לתשובתך: ",
    "⚠ Approval needed: ": "⚠ נדרש אישור: ",
    "✗ Not applied: ": "✗ לא הוחל: ",
    "✓ Done: ": "✓ בוצע: ",
    "⏸ Waiting for you: the chat did not continue on its own": "⏸ ממתין לך: הצ׳אט לא המשיך אוטומטית",
  },
  pl: {
    "✓ Task complete: ": "✓ Zadanie ukończone: ",
    "✗ Task failed: ": "✗ Zadanie nie powiodło się: ",
    "⚠ Blocked: ": "⚠ Zablokowane: ",
    "⚠ Budget alert: ": "⚠ Alert budżetowy: ",
    "✎ Progress note: ": "✎ Notatka o postępie: ",
    "⏸ Waiting for your answer: ": "⏸ Oczekiwanie na Twoją odpowiedź: ",
    "⚠ Approval needed: ": "⚠ Wymagane zatwierdzenie: ",
    "✗ Not applied: ": "✗ Nie zastosowano: ",
    "✓ Done: ": "✓ Gotowe: ",
    "⏸ Waiting for you: the chat did not continue on its own": "⏸ Oczekiwanie na Ciebie: czat nie był kontynuowany automatycznie",
  },
  nl: {
    "✓ Task complete: ": "✓ Taak voltooid: ",
    "✗ Task failed: ": "✗ Taak mislukt: ",
    "⚠ Blocked: ": "⚠ Geblokkeerd: ",
    "⚠ Budget alert: ": "⚠ Budgetmelding: ",
    "✎ Progress note: ": "✎ Voortgangsnotitie: ",
    "⏸ Waiting for your answer: ": "⏸ Wachten op je antwoord: ",
    "⚠ Approval needed: ": "⚠ Goedkeuring vereist: ",
    "✗ Not applied: ": "✗ Niet toegepast: ",
    "✓ Done: ": "✓ Klaar: ",
    "⏸ Waiting for you: the chat did not continue on its own": "⏸ Wachten op jou: de chat ging niet automatisch verder",
  },
  tr: {
    "✓ Task complete: ": "✓ Görev tamamlandı: ",
    "✗ Task failed: ": "✗ Görev başarısız: ",
    "⚠ Blocked: ": "⚠ Engellendi: ",
    "⚠ Budget alert: ": "⚠ Bütçe uyarısı: ",
    "✎ Progress note: ": "✎ İlerleme notu: ",
    "⏸ Waiting for your answer: ": "⏸ Yanıtınız bekleniyor: ",
    "⚠ Approval needed: ": "⚠ Onay gerekli: ",
    "✗ Not applied: ": "✗ Uygulanmadı: ",
    "✓ Done: ": "✓ Tamamlandı: ",
    "⏸ Waiting for you: the chat did not continue on its own": "⏸ Sizi bekliyor: sohbet otomatik olarak devam etmedi",
  },
};

function notificationTitle(title, language) {
  if (typeof title !== "string" || !title) return "Fleet";
  for (const [prefix, translated] of Object.entries(notificationPrefixes[language] || {})) {
    if (title.startsWith(prefix)) return translated + title.slice(prefix.length);
  }
  return title;
}

self.addEventListener("push", (event) => {
  let payload = { title: "Fleet", body: "" };
  try {
    payload = event.data?.json() ?? payload;
  } catch {
    // A malformed payload still surfaces a generic notification.
  }
  const { title, body, url } = payload;
  event.waitUntil((async () => {
    const language = await notificationLanguage();
    await self.registration.showNotification(notificationTitle(title, language), {
      body: body || "",
      icon: "/app-icons/icon-192.png",
      // No dedicated monochrome badge asset exists yet; the platform falls
      // back to a generic glyph when the field is omitted.
      data: { url: url || self.location.origin },
    });
  })());
});

self.addEventListener("notificationclick", (event) => {
  event.notification.close();
  event.waitUntil(openNotificationTarget(event.notification.data?.url));
});

// openNotificationTarget brings the user to a notification's link: a task's
// record (/orchestrator/tasks/<id>), a chat conversation (/chat?c=<id>), or
// just the app for a link to its root.
//
// - The link is moved onto this worker's origin. FLEET_PUBLIC_URL can name a
//   different host than the one this browser uses, but the subscription was
//   made here, and the session cookie lives here.
// - Only a tab already in the link's section (the Operations Center for a
//   task, Chat for a conversation) is navigated. Navigating reloads the page,
//   so anything unsaved in that tab is lost; a tab elsewhere in the app is
//   never reloaded for a link it was not showing. With no such tab the link
//   opens in a new window, or, in a browser that opens none from a click
//   (Safari), in the most recently used tab (see openOrReuse).
// - Only top-level windows count: a same-origin frame inside a page (an
//   email preview, say) is a window client too, but it is not a tab.
// - The browser grants one window action (focus or open) per click, so the
//   tab is chosen before that action is spent, and navigate() — which needs
//   no such grant, only a tab this worker controls — runs whether or not the
//   focus succeeds.
async function openNotificationTarget(link) {
  const origin = self.location.origin;
  const given = new URL(link || "/", origin);
  // Each part is assigned onto a URL of this origin rather than re-parsed as
  // a string: a path beginning "//" (https://a.example//b.example/x) would
  // otherwise read as a link to another host. Assigning never changes the host.
  const target = new URL(origin);
  target.pathname = given.pathname;
  target.search = given.search;
  target.hash = given.hash;
  const section = target.pathname.split("/")[1] || "";
  if (!section) {
    // The app root names no destination: bring the app forward wherever it is.
    const [any] = topLevel(await self.clients.matchAll({ type: "window", includeUncontrolled: true }));
    return any ? any.focus() : self.clients.openWindow(target.href);
  }
  // matchAll without includeUncontrolled lists only the windows this worker
  // controls, most recently focused first.
  const tabs = topLevel(await self.clients.matchAll({ type: "window" }));
  const tab = tabs.find((c) => new URL(c.url).pathname.split("/")[1] === section);
  if (!tab) return openOrReuse(target.href);
  await tab.focus().catch(() => undefined);
  return tab.navigate(target.href);
}

// topLevel keeps the window clients that are tabs, dropping same-origin frames.
const topLevel = (list) => list.filter((c) => c.frameType === "top-level");

// isWebKit says whether this worker runs in WebKit: Safari, and every browser
// on iOS and iPadOS. Chromium's user agent carries "AppleWebKit" too, so it is
// told apart by its "Chrome/" (or "Chromium/") token; Firefox carries neither.
function isWebKit() {
  const ua = self.navigator.userAgent;
  return /AppleWebKit\//.test(ua) && !/(Chrome|Chromium)\//.test(ua);
}

// LATE_WINDOW_MS is how long a click in WebKit waits, after openWindow came
// back without a window, for one that opens late. It must stay well under
// WebKit's 2 s user-gesture lifetime for a notification click
// (ServiceWorkerGlobalScope::userGestureLifetime): past it, focus() is refused
// and the tab the click reuses would change in the background.
const LATE_WINDOW_MS = 1000;

// openOrReuse opens href in a new window. In WebKit, where a click's openWindow
// opens nothing, it sends the most recently used fleet tab there instead.
//
// Safari (26.5 on macOS, tested) answers openWindow from a notification click
// with null and opens no window, so a click there did nothing unless a tab in
// the link's part of the app was open; focus() and navigate() still work. The
// fallback is WebKit's alone: Chromium also answers null when the window it
// opened shows no page of this origin (an error page while fleet is
// unreachable), and reusing a tab then would reload it for nothing.
//
// The windows open before the click are noted first. WebKit is reported to
// answer openWindow before a window it did open exists (WebKit bug 279456,
// seen on iOS; not seen on macOS), so after LATE_WINDOW_MS a window that was
// not there before is taken to be that one, wherever it was redirected, and is
// brought forward. Otherwise the most recently used tab this worker controls
// is brought forward and navigated, which reloads it and loses anything
// unsaved in it, a trade made on purpose over a click that does nothing. With
// only a tab the worker does not control (after a hard reload), that one is
// brought forward, since it cannot be navigated.
async function openOrReuse(href) {
  if (!isWebKit()) return self.clients.openWindow(href);
  const listWindows = async () => topLevel(await self.clients.matchAll({ type: "window", includeUncontrolled: true }));
  const before = new Set((await listWindows()).map((c) => c.id));
  const opened = await self.clients.openWindow(href).catch(() => null);
  if (opened) return opened;
  await new Promise((resolve) => setTimeout(resolve, LATE_WINDOW_MS));
  const windows = await listWindows();
  const late = windows.find((c) => !before.has(c.id));
  if (late) return late.focus().catch(() => null);
  // Only a tab this worker controls can be navigated; most recent first.
  const [tab] = topLevel(await self.clients.matchAll({ type: "window" }));
  if (!tab) return windows[0] ? windows[0].focus().catch(() => null) : null;
  await tab.focus().catch(() => undefined);
  return tab.navigate(href);
}
