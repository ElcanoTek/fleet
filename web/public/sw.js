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
// contain a task's, a chat's or an action's name and is always retained
// verbatim. The first match wins, so a prefix that begins another ("Waiting
// for you: ") comes after it.
const notificationPrefixes = {
  es: {
    "✓ Task complete: ": "✓ Tarea completada: ",
    "✗ Task failed: ": "✗ Tarea fallida: ",
    "⚠ Blocked: ": "⚠ Bloqueada: ",
    "⚠ Budget alert: ": "⚠ Alerta de presupuesto: ",
    "⏸ Budget limit reached: ": "⏸ Límite del presupuesto alcanzado: ",
    "✎ Progress note: ": "✎ Nota de progreso: ",
    "⏸ Waiting for your answer: ": "⏸ Esperando tu respuesta: ",
    "⚠ Approval needed: ": "⚠ Se necesita aprobación: ",
    "✗ Not applied: ": "✗ No aplicado: ",
    "⚠ May have been applied, please check: ": "⚠ Puede que se haya aplicado, compruébalo: ",
    "✓ Done: ": "✓ Hecho: ",
    "✓ Reply finished: ": "✓ Respuesta terminada: ",
    "✓ A reply you asked for has finished": "✓ Ha terminado una respuesta que pediste",
    "⏸ Waiting for you: the chat did not continue on its own": "⏸ Esperando tu respuesta: el chat no continuó automáticamente",
    "⏸ Waiting for you: ": "⏸ Esperando tu respuesta: ",
    "✗ Patrol failed: ": "✗ Patrulla fallida: ",
    "⚠ Patrol needs attention: ": "⚠ La patrulla necesita atención: ",
    "⏸ Patrol paused after repeated failures: ": "⏸ Patrulla en pausa tras varios fallos: ",
    "✗ Timer failed: ": "✗ Temporizador fallido: ",
    "⚠ Timer needs attention: ": "⚠ El temporizador necesita atención: ",
  },
  pt: {
    "✓ Task complete: ": "✓ Tarefa concluída: ",
    "✗ Task failed: ": "✗ Falha na tarefa: ",
    "⚠ Blocked: ": "⚠ Bloqueada: ",
    "⚠ Budget alert: ": "⚠ Alerta de orçamento: ",
    "⏸ Budget limit reached: ": "⏸ Limite do orçamento atingido: ",
    "✎ Progress note: ": "✎ Nota de progresso: ",
    "⏸ Waiting for your answer: ": "⏸ Aguardando sua resposta: ",
    "⚠ Approval needed: ": "⚠ É necessária aprovação: ",
    "✗ Not applied: ": "✗ Não aplicado: ",
    "⚠ May have been applied, please check: ": "⚠ Pode ter sido aplicado, verifique: ",
    "✓ Done: ": "✓ Concluído: ",
    "✓ Reply finished: ": "✓ Resposta concluída: ",
    "✓ A reply you asked for has finished": "✓ Uma resposta que você pediu foi concluída",
    "⏸ Waiting for you: the chat did not continue on its own": "⏸ Aguardando sua resposta: a conversa não continuou automaticamente",
    "⏸ Waiting for you: ": "⏸ Aguardando sua resposta: ",
    "✗ Patrol failed: ": "✗ Falha na patrulha: ",
    "⚠ Patrol needs attention: ": "⚠ A patrulha precisa de atenção: ",
    "⏸ Patrol paused after repeated failures: ": "⏸ Patrulha pausada após falhas repetidas: ",
    "✗ Timer failed: ": "✗ Falha no temporizador: ",
    "⚠ Timer needs attention: ": "⚠ O temporizador precisa de atenção: ",
  },
  de: {
    "✓ Task complete: ": "✓ Aufgabe abgeschlossen: ",
    "✗ Task failed: ": "✗ Aufgabe fehlgeschlagen: ",
    "⚠ Blocked: ": "⚠ Blockiert: ",
    "⚠ Budget alert: ": "⚠ Budgetwarnung: ",
    "⏸ Budget limit reached: ": "⏸ Budgetlimit erreicht: ",
    "✎ Progress note: ": "✎ Fortschrittsnotiz: ",
    "⏸ Waiting for your answer: ": "⏸ Warten auf Ihre Antwort: ",
    "⚠ Approval needed: ": "⚠ Genehmigung erforderlich: ",
    "✗ Not applied: ": "✗ Nicht angewendet: ",
    "⚠ May have been applied, please check: ": "⚠ Möglicherweise angewendet, bitte prüfen: ",
    "✓ Done: ": "✓ Erledigt: ",
    "✓ Reply finished: ": "✓ Antwort fertig: ",
    "✓ A reply you asked for has finished": "✓ Eine von Ihnen angeforderte Antwort ist fertig",
    "⏸ Waiting for you: the chat did not continue on its own": "⏸ Warten auf Sie: Der Chat wurde nicht automatisch fortgesetzt",
    "⏸ Waiting for you: ": "⏸ Warten auf Sie: ",
    "✗ Patrol failed: ": "✗ Patrouille fehlgeschlagen: ",
    "⚠ Patrol needs attention: ": "⚠ Patrouille braucht Aufmerksamkeit: ",
    "⏸ Patrol paused after repeated failures: ": "⏸ Patrouille nach wiederholten Fehlern pausiert: ",
    "✗ Timer failed: ": "✗ Timer fehlgeschlagen: ",
    "⚠ Timer needs attention: ": "⚠ Timer braucht Aufmerksamkeit: ",
  },
  fr: {
    "✓ Task complete: ": "✓ Tâche terminée : ",
    "✗ Task failed: ": "✗ Échec de la tâche : ",
    "⚠ Blocked: ": "⚠ Bloqué : ",
    "⚠ Budget alert: ": "⚠ Alerte de budget : ",
    "⏸ Budget limit reached: ": "⏸ Limite du budget atteinte : ",
    "✎ Progress note: ": "✎ Note d’avancement : ",
    "⏸ Waiting for your answer: ": "⏸ En attente de votre réponse : ",
    "⚠ Approval needed: ": "⚠ Approbation requise : ",
    "✗ Not applied: ": "✗ Non appliqué : ",
    "⚠ May have been applied, please check: ": "⚠ Peut-être appliqué, à vérifier : ",
    "✓ Done: ": "✓ Terminé : ",
    "✓ Reply finished: ": "✓ Réponse terminée : ",
    "✓ A reply you asked for has finished": "✓ Une réponse que vous avez demandée est terminée",
    "⏸ Waiting for you: the chat did not continue on its own": "⏸ En attente de votre réponse : le chat ne s’est pas poursuivi automatiquement",
    "⏸ Waiting for you: ": "⏸ En attente de votre réponse : ",
    "✗ Patrol failed: ": "✗ Échec de la patrouille : ",
    "⚠ Patrol needs attention: ": "⚠ La patrouille demande votre attention : ",
    "⏸ Patrol paused after repeated failures: ": "⏸ Patrouille en pause après des échecs répétés : ",
    "✗ Timer failed: ": "✗ Échec du minuteur : ",
    "⚠ Timer needs attention: ": "⚠ Le minuteur demande votre attention : ",
  },
  it: {
    "✓ Task complete: ": "✓ Attività completata: ",
    "✗ Task failed: ": "✗ Attività non riuscita: ",
    "⚠ Blocked: ": "⚠ Bloccata: ",
    "⚠ Budget alert: ": "⚠ Avviso di budget: ",
    "⏸ Budget limit reached: ": "⏸ Limite del budget raggiunto: ",
    "✎ Progress note: ": "✎ Nota di avanzamento: ",
    "⏸ Waiting for your answer: ": "⏸ In attesa della tua risposta: ",
    "⚠ Approval needed: ": "⚠ Approvazione richiesta: ",
    "✗ Not applied: ": "✗ Non applicato: ",
    "⚠ May have been applied, please check: ": "⚠ Potrebbe essere stato applicato, verifica: ",
    "✓ Done: ": "✓ Fatto: ",
    "✓ Reply finished: ": "✓ Risposta completata: ",
    "✓ A reply you asked for has finished": "✓ Una risposta che hai chiesto è completata",
    "⏸ Waiting for you: the chat did not continue on its own": "⏸ In attesa della tua risposta: la chat non è proseguita automaticamente",
    "⏸ Waiting for you: ": "⏸ In attesa della tua risposta: ",
    "✗ Patrol failed: ": "✗ Pattuglia fallita: ",
    "⚠ Patrol needs attention: ": "⚠ La pattuglia richiede attenzione: ",
    "⏸ Patrol paused after repeated failures: ": "⏸ Pattuglia in pausa dopo ripetuti errori: ",
    "✗ Timer failed: ": "✗ Timer fallito: ",
    "⚠ Timer needs attention: ": "⚠ Il timer richiede attenzione: ",
  },
  hi: {
    "✓ Task complete: ": "✓ कार्य पूर्ण: ",
    "✗ Task failed: ": "✗ कार्य विफल: ",
    "⚠ Blocked: ": "⚠ अवरुद्ध: ",
    "⚠ Budget alert: ": "⚠ बजट चेतावनी: ",
    "⏸ Budget limit reached: ": "⏸ बजट सीमा पूरी हुई: ",
    "✎ Progress note: ": "✎ प्रगति नोट: ",
    "⏸ Waiting for your answer: ": "⏸ आपके उत्तर की प्रतीक्षा में: ",
    "⚠ Approval needed: ": "⚠ स्वीकृति आवश्यक: ",
    "✗ Not applied: ": "✗ लागू नहीं किया गया: ",
    "⚠ May have been applied, please check: ": "⚠ शायद लागू हो गया है, कृपया जाँचें: ",
    "✓ Done: ": "✓ पूर्ण: ",
    "✓ Reply finished: ": "✓ जवाब पूरा हुआ: ",
    "✓ A reply you asked for has finished": "✓ आपका माँगा हुआ जवाब पूरा हो गया",
    "⏸ Waiting for you: the chat did not continue on its own": "⏸ आपकी प्रतीक्षा में: चैट स्वतः आगे नहीं बढ़ी",
    "⏸ Waiting for you: ": "⏸ आपकी प्रतीक्षा में: ",
    "✗ Patrol failed: ": "✗ पैट्रोल विफल: ",
    "⚠ Patrol needs attention: ": "⚠ पैट्रोल पर ध्यान देने की ज़रूरत है: ",
    "⏸ Patrol paused after repeated failures: ": "⏸ बार-बार विफल होने के बाद पैट्रोल रोका गया: ",
    "✗ Timer failed: ": "✗ टाइमर विफल: ",
    "⚠ Timer needs attention: ": "⚠ टाइमर पर ध्यान देने की ज़रूरत है: ",
  },
  bn: {
    "✓ Task complete: ": "✓ কাজ সম্পন্ন: ",
    "✗ Task failed: ": "✗ কাজ ব্যর্থ: ",
    "⚠ Blocked: ": "⚠ অবরুদ্ধ: ",
    "⚠ Budget alert: ": "⚠ বাজেট সতর্কতা: ",
    "⏸ Budget limit reached: ": "⏸ বাজেটের সীমা পূর্ণ: ",
    "✎ Progress note: ": "✎ অগ্রগতির নোট: ",
    "⏸ Waiting for your answer: ": "⏸ আপনার উত্তরের অপেক্ষায়: ",
    "⚠ Approval needed: ": "⚠ অনুমোদন প্রয়োজন: ",
    "✗ Not applied: ": "✗ প্রয়োগ করা হয়নি: ",
    "⚠ May have been applied, please check: ": "⚠ হয়তো প্রয়োগ হয়েছে, অনুগ্রহ করে যাচাই করুন: ",
    "✓ Done: ": "✓ সম্পন্ন: ",
    "✓ Reply finished: ": "✓ উত্তর সম্পূর্ণ: ",
    "✓ A reply you asked for has finished": "✓ আপনার চাওয়া একটি উত্তর সম্পূর্ণ হয়েছে",
    "⏸ Waiting for you: the chat did not continue on its own": "⏸ আপনার অপেক্ষায়: চ্যাট নিজে থেকে এগিয়ে যায়নি",
    "⏸ Waiting for you: ": "⏸ আপনার অপেক্ষায়: ",
    "✗ Patrol failed: ": "✗ প্যাট্রোল ব্যর্থ হয়েছে: ",
    "⚠ Patrol needs attention: ": "⚠ প্যাট্রোলে মনোযোগ প্রয়োজন: ",
    "⏸ Patrol paused after repeated failures: ": "⏸ বারবার ব্যর্থ হওয়ায় প্যাট্রোল বিরতি দেওয়া হয়েছে: ",
    "✗ Timer failed: ": "✗ টাইমার ব্যর্থ হয়েছে: ",
    "⚠ Timer needs attention: ": "⚠ টাইমারে মনোযোগ প্রয়োজন: ",
  },
  uk: {
    "✓ Task complete: ": "✓ Завдання виконано: ",
    "✗ Task failed: ": "✗ Помилка завдання: ",
    "⚠ Blocked: ": "⚠ Заблоковано: ",
    "⚠ Budget alert: ": "⚠ Попередження про бюджет: ",
    "⏸ Budget limit reached: ": "⏸ Досягнуто ліміту бюджету: ",
    "✎ Progress note: ": "✎ Нотатка про перебіг: ",
    "⏸ Waiting for your answer: ": "⏸ Очікування вашої відповіді: ",
    "⚠ Approval needed: ": "⚠ Потрібне підтвердження: ",
    "✗ Not applied: ": "✗ Не застосовано: ",
    "⚠ May have been applied, please check: ": "⚠ Можливо, застосовано, перевірте: ",
    "✓ Done: ": "✓ Готово: ",
    "✓ Reply finished: ": "✓ Відповідь готова: ",
    "✓ A reply you asked for has finished": "✓ Відповідь, яку ви просили, готова",
    "⏸ Waiting for you: the chat did not continue on its own": "⏸ Очікування на вас: чат не продовжився автоматично",
    "⏸ Waiting for you: ": "⏸ Очікування на вас: ",
    "✗ Patrol failed: ": "✗ Помилка патруля: ",
    "⚠ Patrol needs attention: ": "⚠ Патруль потребує уваги: ",
    "⏸ Patrol paused after repeated failures: ": "⏸ Патруль призупинено після повторних помилок: ",
    "✗ Timer failed: ": "✗ Помилка таймера: ",
    "⚠ Timer needs attention: ": "⚠ Таймер потребує уваги: ",
  },
  zh: {
    "✓ Task complete: ": "✓ 任务已完成：",
    "✗ Task failed: ": "✗ 任务失败：",
    "⚠ Blocked: ": "⚠ 已阻塞：",
    "⚠ Budget alert: ": "⚠ 预算提醒：",
    "⏸ Budget limit reached: ": "⏸ 已达预算上限：",
    "✎ Progress note: ": "✎ 进度说明：",
    "⏸ Waiting for your answer: ": "⏸ 等待您的回复：",
    "⚠ Approval needed: ": "⚠ 需要审批：",
    "✗ Not applied: ": "✗ 未应用：",
    "⚠ May have been applied, please check: ": "⚠ 可能已应用，请检查：",
    "✓ Done: ": "✓ 完成：",
    "✓ Reply finished: ": "✓ 回复已完成：",
    "✓ A reply you asked for has finished": "✓ 您请求的回复已完成",
    "⏸ Waiting for you: the chat did not continue on its own": "⏸ 等待您操作：对话未能自动继续",
    "⏸ Waiting for you: ": "⏸ 等待您操作：",
    "✗ Patrol failed: ": "✗ 巡检失败：",
    "⚠ Patrol needs attention: ": "⚠ 巡检需要关注：",
    "⏸ Patrol paused after repeated failures: ": "⏸ 巡检因多次失败已暂停：",
    "✗ Timer failed: ": "✗ 定时器失败：",
    "⚠ Timer needs attention: ": "⚠ 定时器需要关注：",
  },
  ja: {
    "✓ Task complete: ": "✓ タスク完了：",
    "✗ Task failed: ": "✗ タスク失敗：",
    "⚠ Blocked: ": "⚠ ブロック中：",
    "⚠ Budget alert: ": "⚠ 予算アラート：",
    "⏸ Budget limit reached: ": "⏸ 予算の上限に達しました：",
    "✎ Progress note: ": "✎ 進捗メモ：",
    "⏸ Waiting for your answer: ": "⏸ 回答をお待ちしています：",
    "⚠ Approval needed: ": "⚠ 承認が必要です：",
    "✗ Not applied: ": "✗ 未適用：",
    "⚠ May have been applied, please check: ": "⚠ 適用された可能性があります。ご確認ください：",
    "✓ Done: ": "✓ 完了：",
    "✓ Reply finished: ": "✓ 返信が完了しました：",
    "✓ A reply you asked for has finished": "✓ 依頼した返信が完了しました",
    "⏸ Waiting for you: the chat did not continue on its own": "⏸ 応答待ち：チャットが自動で続行されませんでした",
    "⏸ Waiting for you: ": "⏸ 応答待ち：",
    "✗ Patrol failed: ": "✗ パトロール失敗: ",
    "⚠ Patrol needs attention: ": "⚠ パトロールに対応が必要です: ",
    "⏸ Patrol paused after repeated failures: ": "⏸ 失敗が続いたためパトロールを一時停止: ",
    "✗ Timer failed: ": "✗ タイマー失敗: ",
    "⚠ Timer needs attention: ": "⚠ タイマーに対応が必要です: ",
  },
  ko: {
    "✓ Task complete: ": "✓ 작업 완료: ",
    "✗ Task failed: ": "✗ 작업 실패: ",
    "⚠ Blocked: ": "⚠ 차단됨: ",
    "⚠ Budget alert: ": "⚠ 예산 알림: ",
    "⏸ Budget limit reached: ": "⏸ 예산 한도 도달: ",
    "✎ Progress note: ": "✎ 진행 메모: ",
    "⏸ Waiting for your answer: ": "⏸ 답변을 기다리는 중: ",
    "⚠ Approval needed: ": "⚠ 승인 필요: ",
    "✗ Not applied: ": "✗ 적용되지 않음: ",
    "⚠ May have been applied, please check: ": "⚠ 적용되었을 수 있으니 확인하세요: ",
    "✓ Done: ": "✓ 완료: ",
    "✓ Reply finished: ": "✓ 답변 완료: ",
    "✓ A reply you asked for has finished": "✓ 요청한 답변이 완료되었습니다",
    "⏸ Waiting for you: the chat did not continue on its own": "⏸ 응답 대기 중: 채팅이 자동으로 계속되지 않았습니다",
    "⏸ Waiting for you: ": "⏸ 응답 대기 중: ",
    "✗ Patrol failed: ": "✗ 패트롤 실패: ",
    "⚠ Patrol needs attention: ": "⚠ 패트롤에 주의 필요: ",
    "⏸ Patrol paused after repeated failures: ": "⏸ 반복된 실패로 패트롤 일시 중지됨: ",
    "✗ Timer failed: ": "✗ 타이머 실패: ",
    "⚠ Timer needs attention: ": "⚠ 타이머에 주의 필요: ",
  },
  ru: {
    "✓ Task complete: ": "✓ Задача выполнена: ",
    "✗ Task failed: ": "✗ Ошибка задачи: ",
    "⚠ Blocked: ": "⚠ Заблокировано: ",
    "⚠ Budget alert: ": "⚠ Предупреждение о бюджете: ",
    "⏸ Budget limit reached: ": "⏸ Достигнут лимит бюджета: ",
    "✎ Progress note: ": "✎ Заметка о ходе работы: ",
    "⏸ Waiting for your answer: ": "⏸ Ожидание вашего ответа: ",
    "⚠ Approval needed: ": "⚠ Требуется подтверждение: ",
    "✗ Not applied: ": "✗ Не применено: ",
    "⚠ May have been applied, please check: ": "⚠ Возможно, применено, проверьте: ",
    "✓ Done: ": "✓ Готово: ",
    "✓ Reply finished: ": "✓ Ответ готов: ",
    "✓ A reply you asked for has finished": "✓ Ответ, который вы просили, готов",
    "⏸ Waiting for you: the chat did not continue on its own": "⏸ Ожидание ответа: чат не продолжился автоматически",
    "⏸ Waiting for you: ": "⏸ Ожидание ответа: ",
    "✗ Patrol failed: ": "✗ Ошибка патруля: ",
    "⚠ Patrol needs attention: ": "⚠ Патруль требует внимания: ",
    "⏸ Patrol paused after repeated failures: ": "⏸ Патруль приостановлен после повторных ошибок: ",
    "✗ Timer failed: ": "✗ Ошибка таймера: ",
    "⚠ Timer needs attention: ": "⚠ Таймер требует внимания: ",
  },
  ar: {
    "✓ Task complete: ": "✓ اكتملت المهمة: ",
    "✗ Task failed: ": "✗ فشلت المهمة: ",
    "⚠ Blocked: ": "⚠ محجوب: ",
    "⚠ Budget alert: ": "⚠ تنبيه الميزانية: ",
    "⏸ Budget limit reached: ": "⏸ تم بلوغ حد الميزانية: ",
    "✎ Progress note: ": "✎ ملاحظة التقدم: ",
    "⏸ Waiting for your answer: ": "⏸ بانتظار إجابتك: ",
    "⚠ Approval needed: ": "⚠ يلزم الاعتماد: ",
    "✗ Not applied: ": "✗ لم يُطبَّق: ",
    "⚠ May have been applied, please check: ": "⚠ ربما تم تطبيقه، يُرجى التحقق: ",
    "✓ Done: ": "✓ تم: ",
    "✓ Reply finished: ": "✓ اكتمل الرد: ",
    "✓ A reply you asked for has finished": "✓ اكتمل رد طلبته",
    "⏸ Waiting for you: the chat did not continue on its own": "⏸ بانتظارك: لم تستمر المحادثة تلقائياً",
    "⏸ Waiting for you: ": "⏸ بانتظارك: ",
    "✗ Patrol failed: ": "✗ فشلت الدورية: ",
    "⚠ Patrol needs attention: ": "⚠ الدورية تحتاج إلى انتباه: ",
    "⏸ Patrol paused after repeated failures: ": "⏸ أُوقفت الدورية مؤقتًا بعد إخفاقات متكررة: ",
    "✗ Timer failed: ": "✗ فشل المؤقّت: ",
    "⚠ Timer needs attention: ": "⚠ المؤقّت يحتاج إلى انتباه: ",
  },
  he: {
    "✓ Task complete: ": "✓ המשימה הושלמה: ",
    "✗ Task failed: ": "✗ המשימה נכשלה: ",
    "⚠ Blocked: ": "⚠ חסום: ",
    "⚠ Budget alert: ": "⚠ התראת תקציב: ",
    "⏸ Budget limit reached: ": "⏸ התקציב הגיע לתקרה: ",
    "✎ Progress note: ": "✎ הערת התקדמות: ",
    "⏸ Waiting for your answer: ": "⏸ ממתין לתשובתך: ",
    "⚠ Approval needed: ": "⚠ נדרש אישור: ",
    "✗ Not applied: ": "✗ לא הוחל: ",
    "⚠ May have been applied, please check: ": "⚠ ייתכן שהוחל, כדאי לבדוק: ",
    "✓ Done: ": "✓ בוצע: ",
    "✓ Reply finished: ": "✓ התשובה הסתיימה: ",
    "✓ A reply you asked for has finished": "✓ תשובה שביקשת הסתיימה",
    "⏸ Waiting for you: the chat did not continue on its own": "⏸ ממתין לך: הצ׳אט לא המשיך אוטומטית",
    "⏸ Waiting for you: ": "⏸ ממתין לך: ",
    "✗ Patrol failed: ": "✗ הסיור נכשל: ",
    "⚠ Patrol needs attention: ": "⚠ הסיור דורש תשומת לב: ",
    "⏸ Patrol paused after repeated failures: ": "⏸ הסיור הושהה אחרי כשלים חוזרים: ",
    "✗ Timer failed: ": "✗ הטיימר נכשל: ",
    "⚠ Timer needs attention: ": "⚠ הטיימר דורש תשומת לב: ",
  },
  pl: {
    "✓ Task complete: ": "✓ Zadanie ukończone: ",
    "✗ Task failed: ": "✗ Zadanie nie powiodło się: ",
    "⚠ Blocked: ": "⚠ Zablokowane: ",
    "⚠ Budget alert: ": "⚠ Alert budżetowy: ",
    "⏸ Budget limit reached: ": "⏸ Osiągnięto limit budżetu: ",
    "✎ Progress note: ": "✎ Notatka o postępie: ",
    "⏸ Waiting for your answer: ": "⏸ Oczekiwanie na Twoją odpowiedź: ",
    "⚠ Approval needed: ": "⚠ Wymagane zatwierdzenie: ",
    "✗ Not applied: ": "✗ Nie zastosowano: ",
    "⚠ May have been applied, please check: ": "⚠ Być może zastosowano, sprawdź: ",
    "✓ Done: ": "✓ Gotowe: ",
    "✓ Reply finished: ": "✓ Odpowiedź gotowa: ",
    "✓ A reply you asked for has finished": "✓ Odpowiedź na Twoją prośbę jest gotowa",
    "⏸ Waiting for you: the chat did not continue on its own": "⏸ Oczekiwanie na Ciebie: czat nie był kontynuowany automatycznie",
    "⏸ Waiting for you: ": "⏸ Oczekiwanie na Ciebie: ",
    "✗ Patrol failed: ": "✗ Patrol nie powiódł się: ",
    "⚠ Patrol needs attention: ": "⚠ Patrol wymaga uwagi: ",
    "⏸ Patrol paused after repeated failures: ": "⏸ Patrol wstrzymany po powtarzających się błędach: ",
    "✗ Timer failed: ": "✗ Minutnik nie powiódł się: ",
    "⚠ Timer needs attention: ": "⚠ Minutnik wymaga uwagi: ",
  },
  nl: {
    "✓ Task complete: ": "✓ Taak voltooid: ",
    "✗ Task failed: ": "✗ Taak mislukt: ",
    "⚠ Blocked: ": "⚠ Geblokkeerd: ",
    "⚠ Budget alert: ": "⚠ Budgetmelding: ",
    "⏸ Budget limit reached: ": "⏸ Budgetlimiet bereikt: ",
    "✎ Progress note: ": "✎ Voortgangsnotitie: ",
    "⏸ Waiting for your answer: ": "⏸ Wachten op je antwoord: ",
    "⚠ Approval needed: ": "⚠ Goedkeuring vereist: ",
    "✗ Not applied: ": "✗ Niet toegepast: ",
    "⚠ May have been applied, please check: ": "⚠ Mogelijk toegepast, controleer dit: ",
    "✓ Done: ": "✓ Klaar: ",
    "✓ Reply finished: ": "✓ Antwoord klaar: ",
    "✓ A reply you asked for has finished": "✓ Een antwoord waar je om vroeg is klaar",
    "⏸ Waiting for you: the chat did not continue on its own": "⏸ Wachten op jou: de chat ging niet automatisch verder",
    "⏸ Waiting for you: ": "⏸ Wachten op jou: ",
    "✗ Patrol failed: ": "✗ Patrouille mislukt: ",
    "⚠ Patrol needs attention: ": "⚠ Patrouille heeft aandacht nodig: ",
    "⏸ Patrol paused after repeated failures: ": "⏸ Patrouille gepauzeerd na herhaalde fouten: ",
    "✗ Timer failed: ": "✗ Timer mislukt: ",
    "⚠ Timer needs attention: ": "⚠ Timer heeft aandacht nodig: ",
  },
  tr: {
    "✓ Task complete: ": "✓ Görev tamamlandı: ",
    "✗ Task failed: ": "✗ Görev başarısız: ",
    "⚠ Blocked: ": "⚠ Engellendi: ",
    "⚠ Budget alert: ": "⚠ Bütçe uyarısı: ",
    "⏸ Budget limit reached: ": "⏸ Bütçe sınırına ulaşıldı: ",
    "✎ Progress note: ": "✎ İlerleme notu: ",
    "⏸ Waiting for your answer: ": "⏸ Yanıtınız bekleniyor: ",
    "⚠ Approval needed: ": "⚠ Onay gerekli: ",
    "✗ Not applied: ": "✗ Uygulanmadı: ",
    "⚠ May have been applied, please check: ": "⚠ Uygulanmış olabilir, lütfen kontrol edin: ",
    "✓ Done: ": "✓ Tamamlandı: ",
    "✓ Reply finished: ": "✓ Yanıt tamamlandı: ",
    "✓ A reply you asked for has finished": "✓ İstediğiniz yanıt tamamlandı",
    "⏸ Waiting for you: the chat did not continue on its own": "⏸ Sizi bekliyor: sohbet otomatik olarak devam etmedi",
    "⏸ Waiting for you: ": "⏸ Sizi bekliyor: ",
    "✗ Patrol failed: ": "✗ Devriye başarısız: ",
    "⚠ Patrol needs attention: ": "⚠ Devriye ilgilenilmesini bekliyor: ",
    "⏸ Patrol paused after repeated failures: ": "⏸ Devriye art arda başarısızlıktan sonra duraklatıldı: ",
    "✗ Timer failed: ": "✗ Zamanlayıcı başarısız: ",
    "⚠ Timer needs attention: ": "⚠ Zamanlayıcı ilgilenilmesini bekliyor: ",
  },
};

// Bodies that are one of fleet's own sentences, matched whole: why a patrol's
// run went wrong (internal/httpapi/patrol_alerts.go), in the words the app uses
// for it, and that a chat did not carry on (internal/webpush). Any other body
// (the action a chat waits on) is shown as sent.
const notificationBodies = {
  es: {
    "The chat did not continue on its own.": "El chat no continuó automáticamente.",
    "New: long replies now tell you when they finish. You can turn this off in Settings.": "Novedad: las respuestas largas ahora te avisan cuando terminan. Puedes desactivarlo en Configuración.",
    "A connector needs signing in again.": "Un conector necesita que se vuelva a iniciar sesión.",
    "The AI model did not answer.": "El modelo de IA no respondió.",
    "The AI provider account is out of credits.": "La cuenta del proveedor de IA se ha quedado sin créditos.",
    "The chat has grown too long for its model.": "El chat se ha vuelto demasiado largo para su modelo.",
    "The AI model refused the request.": "El modelo de IA rechazó la solicitud.",
    "The chat's model is no longer available.": "El modelo del chat ya no está disponible.",
    "The run reached its time limit.": "La ejecución alcanzó su límite de tiempo.",
    "The run reached its cost limit.": "La ejecución alcanzó su límite de coste.",
    "A safety check stopped the run.": "Una comprobación de seguridad detuvo la ejecución.",
    "The run could not start.": "La ejecución no pudo iniciarse.",
    "Something went wrong during the run.": "Algo salió mal durante la ejecución.",
  },
  pt: {
    "The chat did not continue on its own.": "A conversa não continuou automaticamente.",
    "New: long replies now tell you when they finish. You can turn this off in Settings.": "Novidade: respostas longas agora avisam quando terminam. Você pode desativar isso em Configurações.",
    "A connector needs signing in again.": "Um conector precisa de um novo login.",
    "The AI model did not answer.": "O modelo de IA não respondeu.",
    "The AI provider account is out of credits.": "A conta do provedor de IA está sem créditos.",
    "The chat has grown too long for its model.": "A conversa ficou longa demais para o modelo dela.",
    "The AI model refused the request.": "O modelo de IA recusou a solicitação.",
    "The chat's model is no longer available.": "O modelo da conversa não está mais disponível.",
    "The run reached its time limit.": "A execução atingiu o limite de tempo.",
    "The run reached its cost limit.": "A execução atingiu o limite de custo.",
    "A safety check stopped the run.": "Uma verificação de segurança interrompeu a execução.",
    "The run could not start.": "Não foi possível iniciar a execução.",
    "Something went wrong during the run.": "Algo deu errado durante a execução.",
  },
  de: {
    "The chat did not continue on its own.": "Der Chat wurde nicht automatisch fortgesetzt.",
    "New: long replies now tell you when they finish. You can turn this off in Settings.": "Neu: Lange Antworten melden sich jetzt, wenn sie fertig sind. Sie können das in den Einstellungen ausschalten.",
    "A connector needs signing in again.": "Bei einem Konnektor ist eine erneute Anmeldung nötig.",
    "The AI model did not answer.": "Das KI-Modell hat nicht geantwortet.",
    "The AI provider account is out of credits.": "Das Guthaben beim KI-Anbieter ist aufgebraucht.",
    "The chat has grown too long for its model.": "Der Chat ist zu lang für sein Modell geworden.",
    "The AI model refused the request.": "Das KI-Modell hat die Anfrage abgelehnt.",
    "The chat's model is no longer available.": "Das Modell des Chats ist nicht mehr verfügbar.",
    "The run reached its time limit.": "Der Lauf hat sein Zeitlimit erreicht.",
    "The run reached its cost limit.": "Der Lauf hat sein Kostenlimit erreicht.",
    "A safety check stopped the run.": "Eine Sicherheitsprüfung hat den Lauf gestoppt.",
    "The run could not start.": "Der Lauf konnte nicht starten.",
    "Something went wrong during the run.": "Während des Laufs ist etwas schiefgegangen.",
  },
  fr: {
    "The chat did not continue on its own.": "Le chat ne s’est pas poursuivi automatiquement.",
    "New: long replies now tell you when they finish. You can turn this off in Settings.": "Nouveau : les réponses longues vous préviennent quand elles sont terminées. Vous pouvez désactiver cela dans les Paramètres.",
    "A connector needs signing in again.": "Un connecteur nécessite une nouvelle connexion.",
    "The AI model did not answer.": "Le modèle d’IA n’a pas répondu.",
    "The AI provider account is out of credits.": "Le compte du fournisseur d’IA n’a plus de crédits.",
    "The chat has grown too long for its model.": "La discussion est devenue trop longue pour son modèle.",
    "The AI model refused the request.": "Le modèle d’IA a refusé la demande.",
    "The chat's model is no longer available.": "Le modèle de la discussion n’est plus disponible.",
    "The run reached its time limit.": "L’exécution a atteint sa limite de temps.",
    "The run reached its cost limit.": "L’exécution a atteint sa limite de coût.",
    "A safety check stopped the run.": "Un contrôle de sécurité a arrêté l’exécution.",
    "The run could not start.": "L’exécution n’a pas pu démarrer.",
    "Something went wrong during the run.": "Un problème est survenu pendant l’exécution.",
  },
  it: {
    "The chat did not continue on its own.": "La chat non è proseguita automaticamente.",
    "New: long replies now tell you when they finish. You can turn this off in Settings.": "Novità: le risposte lunghe ora ti avvisano quando terminano. Puoi disattivarlo nelle Impostazioni.",
    "A connector needs signing in again.": "Un connettore richiede un nuovo accesso.",
    "The AI model did not answer.": "Il modello di IA non ha risposto.",
    "The AI provider account is out of credits.": "L'account del provider di IA ha esaurito i crediti.",
    "The chat has grown too long for its model.": "La chat è diventata troppo lunga per il suo modello.",
    "The AI model refused the request.": "Il modello di IA ha rifiutato la richiesta.",
    "The chat's model is no longer available.": "Il modello della chat non è più disponibile.",
    "The run reached its time limit.": "L'esecuzione ha raggiunto il limite di tempo.",
    "The run reached its cost limit.": "L'esecuzione ha raggiunto il limite di costo.",
    "A safety check stopped the run.": "Un controllo di sicurezza ha interrotto l'esecuzione.",
    "The run could not start.": "Non è stato possibile avviare l'esecuzione.",
    "Something went wrong during the run.": "Qualcosa è andato storto durante l'esecuzione.",
  },
  hi: {
    "The chat did not continue on its own.": "चैट स्वतः आगे नहीं बढ़ी।",
    "New: long replies now tell you when they finish. You can turn this off in Settings.": "नया: लंबे जवाब अब पूरे होने पर आपको बताते हैं। आप इसे सेटिंग्स में बंद कर सकते हैं।",
    "A connector needs signing in again.": "एक कनेक्टर में फिर से साइन इन करना ज़रूरी है।",
    "The AI model did not answer.": "AI मॉडल ने जवाब नहीं दिया।",
    "The AI provider account is out of credits.": "AI प्रदाता खाते के क्रेडिट समाप्त हो गए हैं।",
    "The chat has grown too long for its model.": "चैट अपने मॉडल के लिए बहुत लंबी हो गई है।",
    "The AI model refused the request.": "AI मॉडल ने अनुरोध अस्वीकार कर दिया।",
    "The chat's model is no longer available.": "चैट का मॉडल अब उपलब्ध नहीं है।",
    "The run reached its time limit.": "रन अपनी समय सीमा तक पहुँच गया।",
    "The run reached its cost limit.": "रन अपनी लागत सीमा तक पहुँच गया।",
    "A safety check stopped the run.": "एक सुरक्षा जाँच ने रन को रोक दिया।",
    "The run could not start.": "रन शुरू नहीं हो सका।",
    "Something went wrong during the run.": "रन के दौरान कुछ गड़बड़ हो गई।",
  },
  bn: {
    "The chat did not continue on its own.": "চ্যাট নিজে থেকে এগিয়ে যায়নি।",
    "New: long replies now tell you when they finish. You can turn this off in Settings.": "নতুন: দীর্ঘ উত্তর শেষ হলে এখন আপনাকে জানানো হয়। সেটিংসে এটি বন্ধ করতে পারেন।",
    "A connector needs signing in again.": "একটি কানেক্টরে আবার সাইন ইন করা প্রয়োজন।",
    "The AI model did not answer.": "AI মডেল উত্তর দেয়নি।",
    "The AI provider account is out of credits.": "AI প্রদানকারীর অ্যাকাউন্টে আর ক্রেডিট নেই।",
    "The chat has grown too long for its model.": "চ্যাটটি এর মডেলের জন্য খুব দীর্ঘ হয়ে গেছে।",
    "The AI model refused the request.": "AI মডেল অনুরোধটি প্রত্যাখ্যান করেছে।",
    "The chat's model is no longer available.": "চ্যাটের মডেলটি আর উপলব্ধ নেই।",
    "The run reached its time limit.": "রানটি এর সময়সীমায় পৌঁছেছে।",
    "The run reached its cost limit.": "রানটি এর খরচের সীমায় পৌঁছেছে।",
    "A safety check stopped the run.": "একটি নিরাপত্তা যাচাই রানটি থামিয়ে দিয়েছে।",
    "The run could not start.": "রানটি শুরু করা যায়নি।",
    "Something went wrong during the run.": "রান চলাকালীন কিছু একটা ভুল হয়েছে।",
  },
  uk: {
    "The chat did not continue on its own.": "Чат не продовжився автоматично.",
    "New: long replies now tell you when they finish. You can turn this off in Settings.": "Нове: тепер довгі відповіді повідомляють, коли завершуються. Це можна вимкнути в налаштуваннях.",
    "A connector needs signing in again.": "До одного з конекторів потрібно ввійти знову.",
    "The AI model did not answer.": "ШІ-модель не відповіла.",
    "The AI provider account is out of credits.": "На рахунку постачальника ШІ закінчилися кредити.",
    "The chat has grown too long for its model.": "Чат став задовгим для своєї моделі.",
    "The AI model refused the request.": "ШІ-модель відхилила запит.",
    "The chat's model is no longer available.": "Модель чату більше не доступна.",
    "The run reached its time limit.": "Запуск досяг свого ліміту часу.",
    "The run reached its cost limit.": "Запуск досяг свого ліміту витрат.",
    "A safety check stopped the run.": "Перевірка безпеки зупинила запуск.",
    "The run could not start.": "Не вдалося почати запуск.",
    "Something went wrong during the run.": "Під час запуску щось пішло не так.",
  },
  zh: {
    "The chat did not continue on its own.": "对话未能自动继续。",
    "New: long replies now tell you when they finish. You can turn this off in Settings.": "新功能：长时间回复完成时现在会通知您。您可以在设置中关闭此功能。",
    "A connector needs signing in again.": "有一个连接器需要重新登录。",
    "The AI model did not answer.": "AI 模型没有响应。",
    "The AI provider account is out of credits.": "AI 提供商账户的额度已用完。",
    "The chat has grown too long for its model.": "聊天内容过长，超出了其模型的限制。",
    "The AI model refused the request.": "AI 模型拒绝了该请求。",
    "The chat's model is no longer available.": "该聊天的模型已不再可用。",
    "The run reached its time limit.": "本次运行已达到时间上限。",
    "The run reached its cost limit.": "本次运行已达到费用上限。",
    "A safety check stopped the run.": "安全检查停止了本次运行。",
    "The run could not start.": "本次运行无法启动。",
    "Something went wrong during the run.": "运行过程中出现了问题。",
  },
  ja: {
    "The chat did not continue on its own.": "チャットが自動で続行されませんでした。",
    "New: long replies now tell you when they finish. You can turn this off in Settings.": "新機能：時間のかかる返信が完了すると通知されるようになりました。設定でオフにできます。",
    "A connector needs signing in again.": "再度サインインが必要なコネクタがあります。",
    "The AI model did not answer.": "AI モデルが応答しませんでした。",
    "The AI provider account is out of credits.": "AI プロバイダーのアカウントのクレジットがなくなりました。",
    "The chat has grown too long for its model.": "チャットがモデルの上限を超える長さになりました。",
    "The AI model refused the request.": "AI モデルがリクエストを拒否しました。",
    "The chat's model is no longer available.": "チャットのモデルは利用できなくなりました。",
    "The run reached its time limit.": "実行が制限時間に達しました。",
    "The run reached its cost limit.": "実行がコスト上限に達しました。",
    "A safety check stopped the run.": "安全性チェックにより実行が停止されました。",
    "The run could not start.": "実行を開始できませんでした。",
    "Something went wrong during the run.": "実行中に問題が発生しました。",
  },
  ko: {
    "The chat did not continue on its own.": "채팅이 자동으로 계속되지 않았습니다.",
    "New: long replies now tell you when they finish. You can turn this off in Settings.": "새 기능: 이제 오래 걸리는 답변이 완료되면 알려 드립니다. 설정에서 끌 수 있습니다.",
    "A connector needs signing in again.": "다시 로그인해야 하는 커넥터가 있습니다.",
    "The AI model did not answer.": "AI 모델이 응답하지 않았습니다.",
    "The AI provider account is out of credits.": "AI 제공업체 계정의 크레딧이 모두 소진되었습니다.",
    "The chat has grown too long for its model.": "채팅이 모델에 비해 너무 길어졌습니다.",
    "The AI model refused the request.": "AI 모델이 요청을 거부했습니다.",
    "The chat's model is no longer available.": "채팅의 모델을 더 이상 사용할 수 없습니다.",
    "The run reached its time limit.": "실행이 시간 제한에 도달했습니다.",
    "The run reached its cost limit.": "실행이 비용 한도에 도달했습니다.",
    "A safety check stopped the run.": "안전 검사로 실행이 중지되었습니다.",
    "The run could not start.": "실행을 시작할 수 없었습니다.",
    "Something went wrong during the run.": "실행 중에 문제가 발생했습니다.",
  },
  ru: {
    "The chat did not continue on its own.": "Чат не продолжился автоматически.",
    "New: long replies now tell you when they finish. You can turn this off in Settings.": "Новое: долгие ответы теперь сообщают о завершении. Это можно отключить в настройках.",
    "A connector needs signing in again.": "В один из коннекторов нужно войти заново.",
    "The AI model did not answer.": "ИИ-модель не ответила.",
    "The AI provider account is out of credits.": "На счёте провайдера ИИ закончились кредиты.",
    "The chat has grown too long for its model.": "Чат стал слишком длинным для своей модели.",
    "The AI model refused the request.": "ИИ-модель отклонила запрос.",
    "The chat's model is no longer available.": "Модель чата больше недоступна.",
    "The run reached its time limit.": "Запуск достиг лимита времени.",
    "The run reached its cost limit.": "Запуск достиг лимита расходов.",
    "A safety check stopped the run.": "Проверка безопасности остановила запуск.",
    "The run could not start.": "Не удалось начать запуск.",
    "Something went wrong during the run.": "Во время запуска что-то пошло не так.",
  },
  ar: {
    "The chat did not continue on its own.": "لم تستمر المحادثة تلقائياً.",
    "New: long replies now tell you when they finish. You can turn this off in Settings.": "جديد: تُعلمك الردود الطويلة الآن عند اكتمالها. يمكنك إيقاف ذلك من الإعدادات.",
    "A connector needs signing in again.": "يحتاج أحد الموصلات إلى تسجيل الدخول من جديد.",
    "The AI model did not answer.": "لم يستجب نموذج الذكاء الاصطناعي.",
    "The AI provider account is out of credits.": "نفد رصيد حساب مزوّد الذكاء الاصطناعي.",
    "The chat has grown too long for its model.": "أصبحت المحادثة أطول مما يسمح به نموذجها.",
    "The AI model refused the request.": "رفض نموذج الذكاء الاصطناعي الطلب.",
    "The chat's model is no longer available.": "لم يعد نموذج المحادثة متاحًا.",
    "The run reached its time limit.": "بلغ التشغيل حدّه الزمني.",
    "The run reached its cost limit.": "بلغ التشغيل حدّ التكلفة.",
    "A safety check stopped the run.": "أوقف فحص أمان عملية التشغيل.",
    "The run could not start.": "تعذّر بدء التشغيل.",
    "Something went wrong during the run.": "حدث خطأ ما أثناء التشغيل.",
  },
  he: {
    "The chat did not continue on its own.": "הצ׳אט לא המשיך אוטומטית.",
    "New: long replies now tell you when they finish. You can turn this off in Settings.": "חדש: תשובות ארוכות מודיעות עכשיו כשהן מסתיימות. אפשר לכבות זאת בהגדרות.",
    "A connector needs signing in again.": "יש מחבר שצריך להתחבר אליו מחדש.",
    "The AI model did not answer.": "מודל ה-AI לא הגיב.",
    "The AI provider account is out of credits.": "נגמרו הקרדיטים בחשבון של ספק ה-AI.",
    "The chat has grown too long for its model.": "הצ'אט נעשה ארוך מדי עבור המודל שלו.",
    "The AI model refused the request.": "מודל ה-AI דחה את הבקשה.",
    "The chat's model is no longer available.": "המודל של הצ'אט אינו זמין עוד.",
    "The run reached its time limit.": "ההרצה הגיעה למגבלת הזמן שלה.",
    "The run reached its cost limit.": "ההרצה הגיעה למגבלת העלות שלה.",
    "A safety check stopped the run.": "בדיקת בטיחות עצרה את ההרצה.",
    "The run could not start.": "לא ניתן היה להתחיל את ההרצה.",
    "Something went wrong during the run.": "משהו השתבש במהלך ההרצה.",
  },
  pl: {
    "The chat did not continue on its own.": "Czat nie był kontynuowany automatycznie.",
    "New: long replies now tell you when they finish. You can turn this off in Settings.": "Nowość: długie odpowiedzi informują teraz o zakończeniu. Możesz to wyłączyć w Ustawieniach.",
    "A connector needs signing in again.": "Do jednego z konektorów trzeba zalogować się ponownie.",
    "The AI model did not answer.": "Model AI nie odpowiedział.",
    "The AI provider account is out of credits.": "Na koncie dostawcy AI skończyły się środki.",
    "The chat has grown too long for its model.": "Czat stał się zbyt długi dla swojego modelu.",
    "The AI model refused the request.": "Model AI odrzucił żądanie.",
    "The chat's model is no longer available.": "Model czatu nie jest już dostępny.",
    "The run reached its time limit.": "Uruchomienie osiągnęło limit czasu.",
    "The run reached its cost limit.": "Uruchomienie osiągnęło limit kosztów.",
    "A safety check stopped the run.": "Kontrola bezpieczeństwa zatrzymała uruchomienie.",
    "The run could not start.": "Nie udało się rozpocząć uruchomienia.",
    "Something went wrong during the run.": "Podczas uruchomienia coś poszło nie tak.",
  },
  nl: {
    "The chat did not continue on its own.": "De chat ging niet automatisch verder.",
    "New: long replies now tell you when they finish. You can turn this off in Settings.": "Nieuw: lange antwoorden laten nu weten wanneer ze klaar zijn. Je kunt dit uitzetten in Instellingen.",
    "A connector needs signing in again.": "Bij een connector moet opnieuw worden ingelogd.",
    "The AI model did not answer.": "Het AI-model gaf geen antwoord.",
    "The AI provider account is out of credits.": "Het tegoed van het account bij de AI-provider is op.",
    "The chat has grown too long for its model.": "De chat is te lang geworden voor het model.",
    "The AI model refused the request.": "Het AI-model heeft het verzoek geweigerd.",
    "The chat's model is no longer available.": "Het model van de chat is niet meer beschikbaar.",
    "The run reached its time limit.": "De uitvoering heeft de tijdslimiet bereikt.",
    "The run reached its cost limit.": "De uitvoering heeft de kostenlimiet bereikt.",
    "A safety check stopped the run.": "Een veiligheidscontrole heeft de uitvoering gestopt.",
    "The run could not start.": "De uitvoering kon niet starten.",
    "Something went wrong during the run.": "Er ging iets mis tijdens de uitvoering.",
  },
  tr: {
    "The chat did not continue on its own.": "Sohbet otomatik olarak devam etmedi.",
    "New: long replies now tell you when they finish. You can turn this off in Settings.": "Yeni: Uzun yanıtlar artık tamamlandığında size haber veriyor. Bunu Ayarlar'dan kapatabilirsiniz.",
    "A connector needs signing in again.": "Bir bağlayıcıda yeniden oturum açılması gerekiyor.",
    "The AI model did not answer.": "Yapay zekâ modeli yanıt vermedi.",
    "The AI provider account is out of credits.": "Yapay zekâ sağlayıcısı hesabının kredisi bitti.",
    "The chat has grown too long for its model.": "Sohbet, modeli için fazla uzadı.",
    "The AI model refused the request.": "Yapay zekâ modeli isteği reddetti.",
    "The chat's model is no longer available.": "Sohbetin modeli artık kullanılamıyor.",
    "The run reached its time limit.": "Çalıştırma süre sınırına ulaştı.",
    "The run reached its cost limit.": "Çalıştırma maliyet sınırına ulaştı.",
    "A safety check stopped the run.": "Bir güvenlik denetimi çalıştırmayı durdurdu.",
    "The run could not start.": "Çalıştırma başlatılamadı.",
    "Something went wrong during the run.": "Çalıştırma sırasında bir şeyler ters gitti.",
  },
};

function notificationBody(body, language) {
  if (typeof body !== "string") return "";
  const known = notificationBodies[language] || {};
  return Object.hasOwn(known, body) ? known[body] : body;
}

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
      body: notificationBody(body, language),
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
