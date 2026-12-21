package webui

import (
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
)

// requestLanguage accepts only the UI's supported language tags. It never
// participates in session validation, redirect selection or OIDC state.
func requestLanguage(r *http.Request) string {
	if value := r.URL.Query().Get("lang"); value != "" {
		if language := normalizeLanguage(value); language != "" {
			return language
		}
	}
	if cookie, err := r.Cookie("elcano_language"); err == nil && cookie.Value != "" {
		if language := normalizeLanguage(cookie.Value); language != "" {
			return language
		}
	}
	return ""
}

func normalizeLanguage(value string) string {
	base := strings.ToLower(strings.TrimSpace(value))
	base, _, _ = strings.Cut(strings.ReplaceAll(base, "_", "-"), "-")
	// Return constant string literals per case so CodeQL sees the taint chain
	// from user-controlled query/cookie/header values broken before rendering
	// into <html lang="..."> or redirect URLs.
	switch base {
	case "en":
		return "en"
	case "es":
		return "es"
	case "pt":
		return "pt"
	case "de":
		return "de"
	case "fr":
		return "fr"
	case "it":
		return "it"
	case "hi":
		return "hi"
	case "bn":
		return "bn"
	case "uk":
		return "uk"
	case "zh":
		return "zh"
	case "ja":
		return "ja"
	case "ko":
		return "ko"
	case "ru":
		return "ru"
	case "ar":
		return "ar"
	case "he", "iw":
		return "he"
	case "pl":
		return "pl"
	case "nl":
		return "nl"
	case "tr":
		return "tr"
	default:
		return ""
	}
}

func languageDir(lang string) string {
	switch normalizeLanguage(lang) {
	case "ar", "he":
		return "rtl"
	default:
		return "ltr"
	}
}

type acceptLanguageCandidate struct {
	tag string
	q   float64
}

func parseAcceptLanguage(header string) string {
	if strings.TrimSpace(header) == "" {
		return ""
	}
	var candidates []acceptLanguageCandidate
	for part := range strings.SplitSeq(header, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		tag, params, hasParams := strings.Cut(part, ";")
		tag = strings.TrimSpace(tag)
		if tag == "" {
			continue
		}
		q := 1.0
		valid := true
		if hasParams {
			for param := range strings.SplitSeq(params, ";") {
				k, v, ok := strings.Cut(strings.TrimSpace(param), "=")
				if !ok || !strings.EqualFold(strings.TrimSpace(k), "q") {
					continue
				}
				parsed, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
				if err != nil || parsed < 0 || parsed > 1 {
					valid = false
					break
				}
				q = parsed
			}
		}
		if !valid || q == 0 {
			continue
		}
		candidates = append(candidates, acceptLanguageCandidate{tag: tag, q: q})
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		return candidates[i].q > candidates[j].q
	})
	for _, c := range candidates {
		if selected := normalizeLanguage(c.tag); selected != "" {
			return selected
		}
	}
	return ""
}

// The browser uses its preference list when there is no explicit choice.
// Match that choice for the initial HTML and public share metadata as well.
func pageLanguage(r *http.Request) string {
	if selected := requestLanguage(r); selected != "" {
		return selected
	}
	if selected := parseAcceptLanguage(r.Header.Get("Accept-Language")); selected != "" {
		return selected
	}
	return "en"
}

func localizedBranding(b Branding, locale string) Branding {
	catalog := b.Localizations[locale]
	fallback := defaultBrandingMessages[locale]
	translate := func(source string) string {
		if value := catalog[source]; value != "" {
			return value
		}
		if value := fallback[source]; value != "" {
			return value
		}
		return source
	}
	b.LoginTitle = translate(b.LoginTitle)
	b.LoginTagline = translate(b.LoginTagline)
	b.ShareTitle = translate(b.ShareTitle)
	b.ShareDescription = translate(b.ShareDescription)
	return b
}

// pageTitleMessages translates the page titles fleet itself sets; a title
// from a bundle passes through unchanged.
var pageTitleMessages = map[string]map[string]string{
	"es": {"Analytics": "Analítica", "Guides": "Guías", "Patrols": "Patrullas", "Chat guide": "Guía del chat", "Background tasks guide": "Guía de tareas en segundo plano"},
	"pt": {"Analytics": "Análise", "Guides": "Guias", "Patrols": "Patrulhas", "Chat guide": "Guia do chat", "Background tasks guide": "Guia de tarefas em segundo plano"},
	"de": {"Analytics": "Analysen", "Guides": "Anleitungen", "Patrols": "Patrouillen", "Chat guide": "Chat-Anleitung", "Background tasks guide": "Anleitung für Hintergrundaufgaben"},
	"fr": {"Analytics": "Analytique", "Guides": "Guides", "Patrols": "Patrouilles", "Chat guide": "Guide du chat", "Background tasks guide": "Guide des tâches en arrière-plan"},
	"it": {"Analytics": "Analisi", "Guides": "Guide", "Patrols": "Pattuglie", "Chat guide": "Guida alla chat", "Background tasks guide": "Guida alle attività in background"},
	"hi": {"Analytics": "एनालिटिक्स", "Guides": "गाइड", "Patrols": "पेट्रोल", "Chat guide": "चैट गाइड", "Background tasks guide": "बैकग्राउंड कार्य गाइड"},
	"bn": {"Analytics": "অ্যানালিটিক্স", "Guides": "গাইড", "Patrols": "প্যাট্রোল", "Chat guide": "চ্যাট গাইড", "Background tasks guide": "ব্যাকগ্রাউন্ড টাস্ক গাইড"},
	"uk": {"Analytics": "Аналітика", "Guides": "Посібники", "Patrols": "Патрулі", "Chat guide": "Посібник із чату", "Background tasks guide": "Посібник із фонових завдань"},
	"zh": {"Analytics": "数据分析", "Guides": "指南", "Patrols": "巡检", "Chat guide": "聊天指南", "Background tasks guide": "后台任务指南"},
	"ja": {"Analytics": "アナリティクス", "Guides": "ガイド", "Patrols": "パトロール", "Chat guide": "チャットガイド", "Background tasks guide": "バックグラウンドタスクガイド"},
	"ko": {"Analytics": "분석", "Guides": "가이드", "Patrols": "패트롤", "Chat guide": "채팅 가이드", "Background tasks guide": "백그라운드 작업 가이드"},
	"ru": {"Analytics": "Аналитика", "Guides": "Руководства", "Patrols": "Патрули", "Chat guide": "Руководство по чату", "Background tasks guide": "Руководство по фоновым задачам"},
	"ar": {"Analytics": "التحليلات", "Guides": "الأدلة", "Patrols": "الدوريات", "Chat guide": "دليل المحادثة", "Background tasks guide": "دليل المهام في الخلفية"},
	"he": {"Analytics": "אנליטיקה", "Guides": "מדריכים", "Patrols": "סיורים", "Chat guide": "מדריך צ׳אט", "Background tasks guide": "מדריך משימות רקע"},
	"pl": {"Analytics": "Analityka", "Guides": "Przewodniki", "Patrols": "Patrole", "Chat guide": "Przewodnik po czacie", "Background tasks guide": "Przewodnik po zadaniach w tle"},
	"nl": {"Analytics": "Analyse", "Guides": "Handleidingen", "Patrols": "Patrouilles", "Chat guide": "Chathandleiding", "Background tasks guide": "Handleiding voor achtergrondtaken"},
	"tr": {"Analytics": "Analitik", "Guides": "Kılavuzlar", "Patrols": "Devriyeler", "Chat guide": "Sohbet kılavuzu", "Background tasks guide": "Arka plan görevleri kılavuzu"},
}

func localizedPageTitle(title, locale string) string {
	if value := pageTitleMessages[locale][title]; value != "" {
		return value
	}
	return title
}

func loginLanguageQuery(r *http.Request) string {
	if selected := requestLanguage(r); selected != "" {
		return "&lang=" + selected // supported enum only
	}
	return ""
}

// Only engine-owned fallback branding belongs here. Customer copy is supplied
// by the public projection of that deployment's bundle catalog.
var defaultBrandingMessages = map[string]map[string]string{
	"es": {
		"Fleet — your team's AI workspace":                                                        "Fleet: el espacio de trabajo de IA de tu equipo",
		"Persistent multi-turn conversations with real tool use across files, data, and the web.": "Conversaciones persistentes de varios turnos con uso real de herramientas para archivos, datos y la web.",
		"Welcome aboard.": "Bienvenido a bordo.",
		"Sign in to your workspace and pick up where you left off.": "Inicia sesión en tu espacio de trabajo y retoma donde lo dejaste.",
		"An AI workspace with real tool use.":                       "Un espacio de trabajo de IA que usa herramientas reales.",
	},
	"pt": {
		"Fleet — your team's AI workspace":                                                        "Fleet: o espaço de trabalho de IA da sua equipe",
		"Persistent multi-turn conversations with real tool use across files, data, and the web.": "Conversas persistentes com vários turnos e uso real de ferramentas para arquivos, dados e a Web.",
		"Welcome aboard.": "Boas-vindas a bordo.",
		"Sign in to your workspace and pick up where you left off.": "Entre no seu espaço de trabalho e continue de onde parou.",
		"An AI workspace with real tool use.":                       "Um espaço de trabalho de IA que usa ferramentas reais.",
	},
	"de": {
		"Fleet — your team's AI workspace":                                                        "Fleet — der KI-Arbeitsbereich Ihres Teams",
		"Persistent multi-turn conversations with real tool use across files, data, and the web.": "Dauerhafte mehrstufige Unterhaltungen mit echtem Werkzeugeinsatz über Dateien, Daten und das Web hinweg.",
		"Welcome aboard.": "Willkommen an Bord.",
		"Sign in to your workspace and pick up where you left off.": "Melden Sie sich in Ihrem Arbeitsbereich an und machen Sie dort weiter, wo Sie aufgehört haben.",
		"An AI workspace with real tool use.":                       "Ein KI-Arbeitsbereich mit echtem Werkzeugeinsatz.",
	},
	"fr": {
		"Fleet — your team's AI workspace":                                                        "Fleet — l’espace de travail IA de votre équipe",
		"Persistent multi-turn conversations with real tool use across files, data, and the web.": "Des conversations persistantes en plusieurs échanges avec une véritable utilisation d’outils sur les fichiers, les données et le Web.",
		"Welcome aboard.": "Bienvenue à bord.",
		"Sign in to your workspace and pick up where you left off.": "Connectez-vous à votre espace de travail et reprenez là où vous vous êtes arrêté.",
		"An AI workspace with real tool use.":                       "Un espace de travail IA avec une véritable utilisation d’outils.",
	},
	"it": {
		"Fleet — your team's AI workspace":                                                        "Fleet — lo spazio di lavoro IA del tuo team",
		"Persistent multi-turn conversations with real tool use across files, data, and the web.": "Conversazioni persistenti a più turni con uso reale di strumenti su file, dati e Web.",
		"Welcome aboard.": "Benvenuto a bordo.",
		"Sign in to your workspace and pick up where you left off.": "Accedi al tuo spazio di lavoro e riprendi da dove avevi lasciato.",
		"An AI workspace with real tool use.":                       "Uno spazio di lavoro IA con uso reale di strumenti.",
	},
	"hi": {
		"Fleet — your team's AI workspace":                                                        "Fleet — आपकी टीम का AI कार्यक्षेत्र",
		"Persistent multi-turn conversations with real tool use across files, data, and the web.": "फ़ाइलों, डेटा और वेब पर वास्तविक टूल उपयोग के साथ निरंतर बहु-चरणीय बातचीत।",
		"Welcome aboard.": "स्वागत है।",
		"Sign in to your workspace and pick up where you left off.": "अपने कार्यक्षेत्र में साइन इन करें और वहीं से जारी रखें जहाँ आपने छोड़ा था।",
		"An AI workspace with real tool use.":                       "वास्तविक टूल उपयोग वाला AI कार्यक्षेत्र।",
	},
	"bn": {
		"Fleet — your team's AI workspace":                                                        "Fleet — আপনার দলের AI কর্মক্ষেত্র",
		"Persistent multi-turn conversations with real tool use across files, data, and the web.": "ফাইল, ডেটা এবং ওয়েব জুড়ে বাস্তব টুল ব্যবহারের সাথে নিরবচ্ছিন্ন বহু-পর্বের কথোপকথন।",
		"Welcome aboard.": "স্বাগতম।",
		"Sign in to your workspace and pick up where you left off.": "আপনার কর্মক্ষেত্রে সাইন ইন করুন এবং যেখানে শেষ করেছিলেন সেখান থেকে চালিয়ে যান।",
		"An AI workspace with real tool use.":                       "বাস্তব টুল ব্যবহারসহ একটি AI কর্মক্ষেত্র।",
	},
	"uk": {
		"Fleet — your team's AI workspace":                                                        "Fleet — ШІ-простір вашої команди",
		"Persistent multi-turn conversations with real tool use across files, data, and the web.": "Тривалі багатокрокові розмови зі справжнім використанням інструментів для файлів, даних і вебу.",
		"Welcome aboard.": "Ласкаво просимо.",
		"Sign in to your workspace and pick up where you left off.": "Увійдіть у свій робочий простір і продовжуйте з того місця, де зупинилися.",
		"An AI workspace with real tool use.":                       "Робочий простір ШІ зі справжнім використанням інструментів.",
	},
	"zh": {
		"Fleet — your team's AI workspace":                                                        "Fleet — 您团队的 AI 工作区",
		"Persistent multi-turn conversations with real tool use across files, data, and the web.": "跨文件、数据和网络的持久化多轮对话，支持真实工具调用。",
		"Welcome aboard.": "欢迎使用。",
		"Sign in to your workspace and pick up where you left off.": "登录您的工作区，从上次中断的地方继续。",
		"An AI workspace with real tool use.":                       "支持真实工具调用的 AI 工作区。",
	},
	"ja": {
		"Fleet — your team's AI workspace":                                                        "Fleet — チームのための AI ワークスペース",
		"Persistent multi-turn conversations with real tool use across files, data, and the web.": "ファイル、データ、Web にわたる実際のツール活用を備えた永続的なマルチターン会話。",
		"Welcome aboard.": "ようこそ。",
		"Sign in to your workspace and pick up where you left off.": "ワークスペースにサインインして、前回の続きから再開しましょう。",
		"An AI workspace with real tool use.":                       "実際のツールを活用できる AI ワークスペース。",
	},
	"ko": {
		"Fleet — your team's AI workspace":                                                        "Fleet — 팀을 위한 AI 워크스페이스",
		"Persistent multi-turn conversations with real tool use across files, data, and the web.": "파일, 데이터, 웹 전반에서 실제 도구를 활용하는 지속형 멀티턴 대화.",
		"Welcome aboard.": "환영합니다.",
		"Sign in to your workspace and pick up where you left off.": "워크스페이스에 로그인하고 이전 작업에서 바로 이어서 진행하세요.",
		"An AI workspace with real tool use.":                       "실제 도구를 활용하는 AI 워크스페이스.",
	},
	"ru": {
		"Fleet — your team's AI workspace":                                                        "Fleet — ИИ-пространство вашей команды",
		"Persistent multi-turn conversations with real tool use across files, data, and the web.": "Постоянные многошаговые диалоги с реальным использованием инструментов для работы с файлами, данными и вебом.",
		"Welcome aboard.": "Добро пожаловать.",
		"Sign in to your workspace and pick up where you left off.": "Войдите в рабочее пространство и продолжите с того места, где остановились.",
		"An AI workspace with real tool use.":                       "Рабочее пространство ИИ с реальным использованием инструментов.",
	},
	"ar": {
		"Fleet — your team's AI workspace":                                                        "Fleet — مساحة عمل الذكاء الاصطناعي لفريقك",
		"Persistent multi-turn conversations with real tool use across files, data, and the web.": "محادثات مستمرة متعددة الأدوار مع استخدام فعلي للأدوات عبر الملفات والبيانات والويب.",
		"Welcome aboard.": "مرحباً بك.",
		"Sign in to your workspace and pick up where you left off.": "سجّل الدخول إلى مساحة عملك وواصل من حيث توقفت.",
		"An AI workspace with real tool use.":                       "مساحة عمل ذكاء اصطناعي مع استخدام فعلي للأدوات.",
	},
	"he": {
		"Fleet — your team's AI workspace":                                                        "Fleet — סביבת העבודה החכמה של הצוות שלך",
		"Persistent multi-turn conversations with real tool use across files, data, and the web.": "שיחות מתמשכות מרובות-תורות עם שימוש אמיתי בכלים על פני קבצים, נתונים והאינטרנט.",
		"Welcome aboard.": "ברוכים הבאים.",
		"Sign in to your workspace and pick up where you left off.": "התחברו לסביבת העבודה והמשיכו בדיוק מאיפה שהפסקתם.",
		"An AI workspace with real tool use.":                       "סביבת עבודה של AI עם שימוש אמיתי בכלים.",
	},
	"pl": {
		"Fleet — your team's AI workspace":                                                        "Fleet — przestrzeń robocza AI dla Twojego zespołu",
		"Persistent multi-turn conversations with real tool use across files, data, and the web.": "Trwałe, wieloetapowe rozmowy z rzeczywistym użyciem narzędzi w plikach, danych i sieci.",
		"Welcome aboard.": "Witamy na pokładzie.",
		"Sign in to your workspace and pick up where you left off.": "Zaloguj się do swojej przestrzeni roboczej i kontynuuj od miejsca, w którym skończyłeś.",
		"An AI workspace with real tool use.":                       "Przestrzeń robocza AI z rzeczywistym użyciem narzędzi.",
	},
	"nl": {
		"Fleet — your team's AI workspace":                                                        "Fleet — de AI-werkruimte van je team",
		"Persistent multi-turn conversations with real tool use across files, data, and the web.": "Blijvende meerstapsgesprekken met echt toolgebruik voor bestanden, gegevens en het web.",
		"Welcome aboard.": "Welkom aan boord.",
		"Sign in to your workspace and pick up where you left off.": "Log in op je werkruimte en ga verder waar je was gebleven.",
		"An AI workspace with real tool use.":                       "Een AI-werkruimte met echt toolgebruik.",
	},
	"tr": {
		"Fleet — your team's AI workspace":                                                        "Fleet — ekibinizin yapay zeka çalışma alanı",
		"Persistent multi-turn conversations with real tool use across files, data, and the web.": "Dosyalar, veriler ve web genelinde gerçek araç kullanımıyla kalıcı çok turlu sohbetler.",
		"Welcome aboard.": "Hoş geldiniz.",
		"Sign in to your workspace and pick up where you left off.": "Çalışma alanınıza giriş yapın ve kaldığınız yerden devam edin.",
		"An AI workspace with real tool use.":                       "Gerçek araç kullanımına sahip bir yapay zeka çalışma alanı.",
	},
}

// This short-lived display hint is independent of the authentication cookies.
// Returning it in the landing URL lets an explicit sign-in choice override an
// older localStorage preference before the SPA synchronizes its stores.
const oidcLanguageCookie = "fleet_oidc_language"

func withLanguage(path, language string) string {
	language = normalizeLanguage(language)
	if language == "" {
		return path
	}
	parsed, err := url.Parse(path)
	if err != nil {
		return path
	}
	query := parsed.Query()
	query.Set("lang", language)
	parsed.RawQuery = query.Encode()
	return parsed.String()
}

func requestLanguagePath(r *http.Request, path string) string {
	return withLanguage(path, requestLanguage(r))
}

func oidcLanguagePath(r *http.Request, path string) string {
	return withLanguage(path, cookieValue(r, oidcLanguageCookie))
}
