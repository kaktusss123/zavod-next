import type { NodeInfo } from "../gen/client.js";
import type { IconName } from "./icons.js";

export type SettingsScopeKind = "browser" | "node";

export type SettingsPageId =
  | "display"
  | "delivery"
  | "notifications"
  | "agents"
  | "workspace"
  | "integrations"
  | "nodes"
  | "devices";

/**
 * Canonical page IDs plus legacy deep-link aliases (`session`, `updates`, `peers`)
 * preserved so existing navigation history and callers continue to resolve cleanly.
 */
export type SettingsSectionId =
  | SettingsPageId
  | "session"
  | "updates"
  | "peers";

export type LocalPreferenceFieldId =
  | "readingFont"
  | "readingFontSize"
  | "feedColumnWidth"
  | "actionGroupDefault"
  | "visualizationMode"
  | "messageTimeFormat"
  | "showQuotaRings"
  | "showCardPreview"
  | "showCardStatusAge"
  | "busySubmitMode"
  | "submitShortcut"
  | "archiveAutoAdvance"
  | "inboxAdvanceScope"
  | "imageOptimizePreset"
  | "notificationsEnabled"
  | "notificationsSound"
  | "notificationScope"
  | "notificationEvents"
  | "snoozeMorningHour"
  | "snoozeEveningHour"
  | "harnessDefaultModes"
  | "permissionRules";

export interface SettingCatalogField {
  readonly id: string;
  readonly sectionId: SettingsPageId;
  readonly scope: SettingsScopeKind;
  readonly scopeLabel: string;
  readonly nodeScoped?: boolean;
  readonly icon: IconName;
  readonly label: string;
  readonly description: string;
  readonly keywords: readonly string[];
  readonly localField?: LocalPreferenceFieldId;
}

export interface SettingCatalogSection {
  readonly id: SettingsPageId;
  readonly group: "browser" | "node";
  readonly title: string;
  readonly scope: SettingsScopeKind;
  readonly scopeLabel: string;
  readonly icon: IconName;
  readonly resettable: boolean;
  readonly description: string;
}

export interface SettingsSearchHit {
  readonly key: string;
  readonly field: SettingCatalogField;
  readonly nodeId: string | null;
  readonly displayLabel: string;
  readonly sectionLabel: string;
}

export const SETTINGS_SECTIONS: readonly SettingCatalogSection[] = Object.freeze([
  {
    id: "display",
    group: "browser",
    title: "Лента и чтение",
    scope: "browser",
    scopeLabel: "Этот браузер",
    icon: "type",
    resettable: true,
    description:
      "Шрифт, размер текста, ширина колонки, шаги агента, визуализации, время сообщений и вид списка задач.",
  },
  {
    id: "delivery",
    group: "browser",
    title: "Ввод и вложения",
    scope: "browser",
    scopeLabel: "Этот браузер",
    icon: "corner-down-left",
    resettable: true,
    description:
      "Отправка во время работы, горячие клавиши, автопереход по инбоксу и оптимизация изображений.",
  },
  {
    id: "notifications",
    group: "browser",
    title: "Уведомления и таймеры",
    scope: "browser",
    scopeLabel: "Этот браузер",
    icon: "bell",
    resettable: true,
    description:
      "Системные уведомления, область показа, события, звук и часы напоминаний (Snooze).",
  },
  {
    id: "agents",
    group: "node",
    title: "Агенты",
    scope: "node",
    scopeLabel: "Узел",
    icon: "bot",
    resettable: true,
    description:
      "Режимы доступа, правила команд, параметры запуска, умолчания новой сессии, автогенерация названий и Zavod MCP.",
  },
  {
    id: "workspace",
    group: "node",
    title: "Проекты и Git",
    scope: "node",
    scopeLabel: "Узел",
    icon: "folder",
    resettable: false,
    description:
      "Корни поиска проектов, папка клонирования и настройки Git для новых сессий на выбранном узле.",
  },
  {
    id: "integrations",
    group: "node",
    title: "Интеграции",
    scope: "node",
    scopeLabel: "Узел",
    icon: "plug",
    resettable: false,
    description:
      "Трекеры Jira / Confluence через MCP и CLI GitHub / GitLab на выбранном узле.",
  },
  {
    id: "nodes",
    group: "node",
    title: "Узлы",
    scope: "node",
    scopeLabel: "Узел",
    icon: "server",
    resettable: false,
    description:
      "Машины Завода, их имя, иконка, цвет, обновления, ресурсы, хранилище и подключения равноправных узлов.",
  },
  {
    id: "devices",
    group: "node",
    title: "Вход с устройств",
    scope: "node",
    scopeLabel: "Узел",
    icon: "smartphone",
    resettable: false,
    description: "Подключённые браузеры и одноразовый вход с телефона по QR-коду.",
  },
]);

export const SETTINGS_FIELDS: readonly SettingCatalogField[] = Object.freeze([
  // --- Этот браузер: Лента и чтение ---
  {
    id: "readingFont",
    sectionId: "display",
    scope: "browser",
    scopeLabel: "Этот браузер",
    nodeScoped: false,
    icon: "type",
    label: "Шрифт ответов",
    description:
      "Гарнитура текста сообщений и ответов агента в ленте: Системный, Avenir Next или Моноширинный.",
    keywords: [
      "текст",
      "оформление",
      "отображение",
      "лента",
      "чтение",
      "avenir",
      "avenir next",
      "mono",
      "monospace",
      "моно",
      "моноширинный",
      "шрифт",
      "шрифта",
      "системный",
      "appearance",
      "font",
    ],
    localField: "readingFont",
  },
  {
    id: "readingFontSize",
    sectionId: "display",
    scope: "browser",
    scopeLabel: "Этот браузер",
    nodeScoped: false,
    icon: "type",
    label: "Размер шрифта ответов",
    description: "Размер текста сообщений и ответов в ленте: от 10 до 28 px.",
    keywords: [
      "размер",
      "шрифт",
      "шрифта",
      "кегль",
      "крупнее",
      "мельче",
      "px",
      "font size",
      "оформление",
      "лента",
      "чтение",
    ],
    localField: "readingFontSize",
  },
  {
    id: "feedColumnWidth",
    sectionId: "display",
    scope: "browser",
    scopeLabel: "Этот браузер",
    nodeScoped: false,
    icon: "sliders-horizontal",
    label: "Ширина колонки ленты",
    description:
      "Максимальная ширина центральной колонки диалога: Узкая, Обычная, Широкая или Полная.",
    keywords: [
      "ширина",
      "колонка",
      "лента",
      "макет",
      "width",
      "column",
      "narrow",
      "normal",
      "wide",
      "full",
      "оформление",
      "чтение",
    ],
    localField: "feedColumnWidth",
  },
  {
    id: "actionGroupDefault",
    sectionId: "display",
    scope: "browser",
    scopeLabel: "Этот браузер",
    nodeScoped: false,
    icon: "list-tree",
    label: "Шаги агента в ленте",
    description:
      "Показывать группы шагов исполнителя свёрнутыми или развёрнутыми по умолчанию.",
    keywords: [
      "лента",
      "раскрытие",
      "шаги",
      "действия",
      "группы",
      "x-ray",
      "collapsed",
      "expanded",
      "display",
      "оформление",
      "чтение",
    ],
    localField: "actionGroupDefault",
  },
  {
    id: "visualizationMode",
    sectionId: "display",
    scope: "browser",
    scopeLabel: "Этот браузер",
    nodeScoped: false,
    icon: "monitor",
    label: "Визуализации в ленте",
    description:
      "Как открывать встроенные HTML-визуализации: автоматически, свёрнутыми или сразу развёрнутыми.",
    keywords: [
      "визуализация",
      "визуализации",
      "графики",
      "виджеты",
      "iframe",
      "visualization",
      "visualizations",
      "collapsed",
      "expanded",
      "лента",
    ],
    localField: "visualizationMode",
  },
  {
    id: "messageTimeFormat",
    sectionId: "display",
    scope: "browser",
    scopeLabel: "Этот браузер",
    nodeScoped: false,
    icon: "clock",
    label: "Время сообщений",
    description:
      "Формат отметок времени под сообщениями в ленте: относительное, точное или скрыто.",
    keywords: [
      "время",
      "дата",
      "timestamp",
      "time",
      "относительное",
      "точное",
      "скрыть",
      "relative",
      "exact",
      "hidden",
      "лента",
    ],
    localField: "messageTimeFormat",
  },
  {
    id: "showQuotaRings",
    sectionId: "display",
    scope: "browser",
    scopeLabel: "Этот браузер",
    nodeScoped: false,
    icon: "gauge",
    label: "Индикатор квот в списке задач",
    description: "Показывать кольца лимитов подписок внизу боковой панели.",
    keywords: [
      "квоты",
      "лимиты",
      "кольца",
      "подписки",
      "quota",
      "quotas",
      "rings",
      "sidebar",
      "боковая",
    ],
    localField: "showQuotaRings",
  },
  {
    id: "showCardPreview",
    sectionId: "display",
    scope: "browser",
    scopeLabel: "Этот браузер",
    nodeScoped: false,
    icon: "list",
    label: "Превью последнего ответа на карточках",
    description: "Показывать краткий текст последнего результата или ошибки в списке задач.",
    keywords: [
      "превью",
      "карточки",
      "список",
      "задач",
      "preview",
      "card",
      "compact",
      "компактный",
      "боковая",
    ],
    localField: "showCardPreview",
  },
  {
    id: "showCardStatusAge",
    sectionId: "display",
    scope: "browser",
    scopeLabel: "Этот браузер",
    nodeScoped: false,
    icon: "clock",
    label: "Время статуса на карточках",
    description: "Показывать, как давно задача ждёт ответа, работает или завершила ход.",
    keywords: [
      "возраст",
      "время",
      "статус",
      "карточки",
      "age",
      "status",
      "card",
      "список",
      "задач",
    ],
    localField: "showCardStatusAge",
  },

  // --- Этот браузер: Ввод и вложения ---
  {
    id: "busySubmitMode",
    sectionId: "delivery",
    scope: "browser",
    scopeLabel: "Этот браузер",
    nodeScoped: false,
    icon: "corner-down-left",
    label: "Отправка во время работы",
    description: "Уточнить текущий ход (steer) или поставить сообщение в очередь (queue).",
    keywords: [
      "steer",
      "queue",
      "enter",
      "ввод",
      "отправка",
      "очередь",
      "уточнить",
      "delivery",
      "busy",
      "общие",
    ],
    localField: "busySubmitMode",
  },
  {
    id: "submitShortcut",
    sectionId: "delivery",
    scope: "browser",
    scopeLabel: "Этот браузер",
    nodeScoped: false,
    icon: "corner-down-left",
    label: "Клавиша отправки",
    description:
      "Отправлять сообщение по Enter или по ⌘/Ctrl+Enter (оставляя Enter для переноса строки).",
    keywords: [
      "enter",
      "cmd+enter",
      "ctrl+enter",
      "клавиша",
      "сочетание",
      "горячие",
      "перенос",
      "shortcut",
      "submit",
      "ввод",
    ],
    localField: "submitShortcut",
  },
  {
    id: "archiveAutoAdvance",
    sectionId: "delivery",
    scope: "browser",
    scopeLabel: "Этот браузер",
    nodeScoped: false,
    icon: "archive",
    label: "Автопереход после архивации или откладывания",
    description:
      "Когда вы архивируете или откладываете текущую задачу, открывать следующую из инбокса.",
    keywords: [
      "архив",
      "архивация",
      "отложить",
      "snooze",
      "инбокс",
      "переход",
      "автопереход",
      "archive",
      "advance",
      "inbox",
    ],
    localField: "archiveAutoAdvance",
  },
  {
    id: "inboxAdvanceScope",
    sectionId: "delivery",
    scope: "browser",
    scopeLabel: "Этот браузер",
    nodeScoped: false,
    icon: "list-checks",
    label: "Какие задачи открывать при переходе",
    description:
      "Все задачи инбокса (готовые, вопросы и ошибки) или только ошибки и ожидающие ответа.",
    keywords: [
      "инбокс",
      "переход",
      "ошибки",
      "вопросы",
      "внимание",
      "inbox",
      "advance",
      "attention",
      "scope",
    ],
    localField: "inboxAdvanceScope",
  },
  {
    id: "imageOptimizePreset",
    sectionId: "delivery",
    scope: "browser",
    scopeLabel: "Этот браузер",
    nodeScoped: false,
    icon: "paperclip",
    label: "Сжатие изображений при загрузке",
    description:
      "Сбалансированное (до 2048 px), компактное (до 1280 px) или без сжатия (оригинал).",
    keywords: [
      "вложения",
      "изображения",
      "картинки",
      "скриншоты",
      "сжатие",
      "оптимизация",
      "оригинал",
      "image",
      "optimize",
      "attachments",
      "compact",
      "balanced",
      "original",
    ],
    localField: "imageOptimizePreset",
  },

  // --- Этот браузер: Уведомления и таймеры ---
  {
    id: "notificationsEnabled",
    sectionId: "notifications",
    scope: "browser",
    scopeLabel: "Этот браузер",
    nodeScoped: false,
    icon: "bell",
    label: "Системные уведомления",
    description:
      "Уведомления браузера, когда в задаче произошло выбранное событие.",
    keywords: [
      "уведомления",
      "нотификации",
      "фон",
      "вкладка",
      "alert",
      "bell",
      "notifications",
      "системные",
      "общие",
    ],
    localField: "notificationsEnabled",
  },
  {
    id: "notificationScope",
    sectionId: "notifications",
    scope: "browser",
    scopeLabel: "Этот браузер",
    nodeScoped: false,
    icon: "bell",
    label: "Когда показывать уведомления",
    description:
      "Только когда вкладка в фоне или также о событиях в других задачах при открытом окне.",
    keywords: [
      "уведомления",
      "фон",
      "другие",
      "задачи",
      "неактивные",
      "область",
      "scope",
      "background",
      "inactive",
    ],
    localField: "notificationScope",
  },
  {
    id: "notificationEvents",
    sectionId: "notifications",
    scope: "browser",
    scopeLabel: "Этот браузер",
    nodeScoped: false,
    icon: "bell",
    label: "О чём сообщать",
    description:
      "События для системных уведомлений и звука: ждёт ответа, ошибка, напоминание (snooze), ход завершён.",
    keywords: [
      "события",
      "сообщать",
      "ждёт",
      "ответа",
      "ошибка",
      "ход",
      "завершён",
      "напоминание",
      "snooze",
      "completed",
      "waiting",
      "error",
      "events",
      "уведомления",
      "звук",
    ],
    localField: "notificationEvents",
  },
  {
    id: "notificationsSound",
    sectionId: "notifications",
    scope: "browser",
    scopeLabel: "Этот браузер",
    nodeScoped: false,
    icon: "bell",
    label: "Тихий звуковой сигнал",
    description:
      "Короткий мягкий тон при выбранных событиях. Работает и без системных уведомлений.",
    keywords: [
      "звук",
      "сигнал",
      "тихий",
      "тон",
      "sound",
      "chime",
      "audio",
      "уведомления",
    ],
    localField: "notificationsSound",
  },
  {
    id: "snoozeMorningHour",
    sectionId: "notifications",
    scope: "browser",
    scopeLabel: "Этот браузер",
    nodeScoped: false,
    icon: "alarm-clock",
    label: "Утро для откладывания (Snooze)",
    description: "Час по умолчанию для пресетов «Завтра» и «В понедельник» (05:00–12:00).",
    keywords: [
      "snooze",
      "отложить",
      "откладывание",
      "напоминание",
      "таймеры",
      "утро",
      "завтра",
      "понедельник",
      "morning",
    ],
    localField: "snoozeMorningHour",
  },
  {
    id: "snoozeEveningHour",
    sectionId: "notifications",
    scope: "browser",
    scopeLabel: "Этот браузер",
    nodeScoped: false,
    icon: "alarm-clock",
    label: "Вечер для откладывания (Snooze)",
    description: "Час для пресета «Сегодня вечером» (15:00–23:00).",
    keywords: [
      "snooze",
      "отложить",
      "откладывание",
      "напоминание",
      "таймеры",
      "вечер",
      "evening",
    ],
    localField: "snoozeEveningHour",
  },

  // --- Узел: Агенты ---
  {
    id: "harnessDefaultModes",
    sectionId: "agents",
    scope: "node",
    scopeLabel: "Узел",
    nodeScoped: true,
    icon: "shield-check",
    label: "Режимы доступа для новых сессий",
    description:
      "Режим доступа по умолчанию для codex и agy при запуске новых сессий.",
    keywords: [
      "агенты",
      "среды",
      "права",
      "разрешения",
      "подтверждение",
      "автоподтверждение",
      "режим",
      "доступа",
      "sandbox",
      "access",
      "codex",
      "agy",
      "pi",
      "новые",
      "сессии",
    ],
    localField: "harnessDefaultModes",
  },
  {
    id: "permissionRules",
    sectionId: "agents",
    scope: "node",
    scopeLabel: "Узел",
    nodeScoped: true,
    icon: "shield-check",
    label: "Правила команд и разрешений",
    description:
      "Правила Shared для agy и шаблоны разрешений и запретов для других сред на узле.",
    keywords: [
      "правила",
      "команд",
      "shared",
      "ask",
      "allow",
      "deny",
      "разрешать",
      "спрашивать",
      "запрещать",
      "разрешения",
      "запреты",
      "permissions",
      "rules",
      "доступ",
      "codex",
      "agy",
      "агенты",
      "среды",
    ],
    localField: "permissionRules",
  },
  {
    id: "nodes.harnessLaunch",
    sectionId: "agents",
    scope: "node",
    scopeLabel: "Узел",
    nodeScoped: true,
    icon: "terminal",
    label: "Запуск сред и прокси",
    description:
      "Необязательная обёртка запуска и переменные окружения (прокси, путь к бинарю) для сред на узле.",
    keywords: [
      "прокси",
      "proxy",
      "http_proxy",
      "https_proxy",
      "all_proxy",
      "env",
      "переменные",
      "окружения",
      "лаунчер",
      "обёртка",
      "wrapper",
      "бинарь",
      "команда",
      "запуска",
      "среды",
      "среда",
      "агенты",
      "agy",
      "codex",
      "pi",
    ],
  },
  {
    id: "nodes.shareCodexAppServer",
    sectionId: "agents",
    scope: "node",
    scopeLabel: "Узел",
    nodeScoped: true,
    icon: "server-cog",
    label: "Общий сервер Codex для одного проекта",
    description:
      "Делить один процесс codex app-server между сессиями с одинаковым набором проектов для экономии памяти.",
    keywords: [
      "codex",
      "app-server",
      "сервер",
      "общий",
      "память",
      "share",
      "shareCodexAppServer",
      "процесс",
      "агенты",
    ],
  },
  {
    id: "nodes.newSessionDefaults",
    sectionId: "agents",
    scope: "node",
    scopeLabel: "Узел",
    nodeScoped: true,
    icon: "bot",
    label: "Агент и модель по умолчанию",
    description:
      "Среда, модель и глубина рассуждения, выбранные в черновике новой сессии на узле.",
    keywords: [
      "новая",
      "сессия",
      "умолчания",
      "модель",
      "агент",
      "среда",
      "черновик",
      "автоматически",
      "default",
      "defaults",
      "new session",
      "model",
      "harness",
      "codex",
      "agy",
      "pi",
    ],
  },
  {
    id: "nodes.autoRename",
    sectionId: "agents",
    scope: "node",
    scopeLabel: "Узел",
    nodeScoped: true,
    icon: "sparkles",
    label: "Автогенерация названий",
    description:
      "Агент придумывает короткое название новой сессии, язык заголовков и подсказка стиля.",
    keywords: [
      "автогенерация",
      "автопереименование",
      "переименование",
      "перегенерировать",
      "название",
      "названия",
      "заголовок",
      "язык",
      "стиль",
      "имя",
      "сессия",
      "модель",
      "auto-rename",
      "autorename",
      "rename",
      "title",
      "regenerate",
      "language",
      "style",
      "llm",
    ],
  },
  {
    id: "nodes.triggerModel",
    sectionId: "agents",
    scope: "node",
    scopeLabel: "Узел",
    nodeScoped: true,
    icon: "bell",
    label: "Модель для триггеров",
    description:
      "Лёгкая модель для оценки новых комментариев в PR/MR до запуска основного чата (по умолчанию — модель чата).",
    keywords: [
      "триггер",
      "триггеры",
      "отбор",
      "фильтр",
      "фильтрация",
      "автоматизации",
      "ревью",
      "наблюдение",
      "модель",
      "trigger",
      "triggers",
      "filter",
      "review",
      "watch",
      "discussion",
      "luna",
    ],
  },
  {
    id: "nodes.mcp",
    sectionId: "agents",
    scope: "node",
    scopeLabel: "Узел",
    nodeScoped: true,
    icon: "network",
    label: "Zavod MCP и субагенты",
    description:
      "Доступ агентов к инструментам сессий через zavod mcp и способ доставки уведомлений от субагентов.",
    keywords: [
      "mcp",
      "zavod_mcp",
      "субагенты",
      "субагент",
      "subagent",
      "subagents",
      "wake",
      "steer",
      "queue",
      "read_only",
      "доступ",
      "инструменты",
    ],
  },

  // --- Узел: Проекты и Git ---
  {
    id: "nodes.projectRoots",
    sectionId: "workspace",
    scope: "node",
    scopeLabel: "Узел",
    nodeScoped: true,
    icon: "folder",
    label: "Папки для поиска проектов",
    description:
      "Дополнительные корни каталога проектов, которые отображаются первыми при выборе репозиториев на узле.",
    keywords: [
      "проекты",
      "папки",
      "корни",
      "каталог",
      "поиск",
      "директории",
      "projects",
      "roots",
      "projectRoots",
      "workspace",
    ],
  },
  {
    id: "nodes.cloneTargetDir",
    sectionId: "workspace",
    scope: "node",
    scopeLabel: "Узел",
    nodeScoped: true,
    icon: "folder-plus",
    label: "Папка клонирования по умолчанию",
    description:
      "Каталог на узле, куда по умолчанию клонируются новые Git-репозитории.",
    keywords: [
      "клон",
      "клонирование",
      "папка",
      "репозиторий",
      "git",
      "clone",
      "cloneTargetDir",
      "workspace",
    ],
  },
  {
    id: "nodes.gitDefaults",
    sectionId: "workspace",
    scope: "node",
    scopeLabel: "Узел",
    nodeScoped: true,
    icon: "git-branch",
    label: "Git в новой сессии",
    description:
      "Режим по умолчанию (рабочая копия или worktree) и автообновление репозиториев (git fetch / pull).",
    keywords: [
      "git",
      "worktree",
      "checkout",
      "pull",
      "fetch",
      "sync",
      "syncRepos",
      "ветка",
      "репозиторий",
      "проекты",
      "workspace",
    ],
  },

  // --- Узел: Интеграции ---
  {
    id: "nodes.atlassian",
    sectionId: "integrations",
    scope: "node",
    scopeLabel: "Узел",
    nodeScoped: true,
    icon: "plug",
    label: "Jira и Confluence",
    description:
      "Поиск и чтение задач и страниц через Zavod MCP, а также основной проект Jira для поиска по номеру.",
    keywords: [
      "jira",
      "confluence",
      "atlassian",
      "cloud",
      "data center",
      "mcp",
      "джира",
      "конфлюенс",
      "токен",
      "интеграции",
      "трекеры",
      "основной",
      "проект",
      "defaultProject",
    ],
  },
  {
    id: "nodes.forgeIntegrations",
    sectionId: "integrations",
    scope: "node",
    scopeLabel: "Узел",
    nodeScoped: true,
    icon: "git-pull-request",
    label: "GitHub и GitLab (gh / glab)",
    description:
      "Проверка и авторизация gh / glab на узле для отображения PR/MR и статуса CI.",
    keywords: [
      "github",
      "gitlab",
      "gh",
      "glab",
      "pr",
      "mr",
      "crq",
      "ci",
      "pipeline",
      "токен",
      "token",
      "интеграции",
      "прокси",
      "запросы",
    ],
  },

  // --- Узел: Узлы ---
  {
    id: "nodes.identity",
    sectionId: "nodes",
    scope: "node",
    scopeLabel: "Узел",
    nodeScoped: true,
    icon: "server",
    label: "Имя, иконка и цвет узла",
    description:
      "Отображаемое имя, иконка и цвет узла в списке сессий и на всех браузерах.",
    keywords: [
      "имя",
      "иконка",
      "значок",
      "цвет",
      "палитра",
      "псевдоним",
      "узла",
      "узел",
      "узлы",
      "node",
      "icon",
      "color",
      "name",
    ],
  },
  {
    id: "nodes.updates",
    sectionId: "nodes",
    scope: "node",
    scopeLabel: "Узел",
    nodeScoped: true,
    icon: "circle-arrow-up",
    label: "Канал и политика обновлений",
    description:
      "Выбор канала stable / edge, фоновая проверка обновлений и автовозобновление ходов после перезапуска.",
    keywords: [
      "обновления",
      "обновление",
      "канал",
      "stable",
      "edge",
      "autoCheck",
      "autoResumeOnUpdate",
      "автопроверка",
      "автовозобновление",
      "версия",
      "updates",
      "channel",
    ],
  },
  {
    id: "nodes.runtime",
    sectionId: "nodes",
    scope: "node",
    scopeLabel: "Узел",
    nodeScoped: true,
    icon: "database",
    label: "Ресурсы и хранилище узла",
    description:
      "Таймаут выгрузки простаивающих процессов, сжатие холодного архива и размер базы SQLite.",
    keywords: [
      "ресурсы",
      "память",
      "простой",
      "таймаут",
      "idle",
      "архив",
      "сжатие",
      "холодный",
      "sqlite",
      "база",
      "хранилище",
      "storage",
      "coldArchiveAgeDays",
      "harnessIdleTimeoutMinutes",
      "runtime",
    ],
  },
  {
    id: "nodes.connections",
    sectionId: "nodes",
    scope: "node",
    scopeLabel: "Узлы",
    nodeScoped: false,
    icon: "network",
    label: "Подключения узлов",
    description: "Подключение новых машин, одноразовые приглашения и отзыв доступа.",
    keywords: [
      "nodes",
      "peers",
      "машины",
      "узлы",
      "узел",
      "подключение",
      "подключения",
      "пригласить",
      "отключить",
      "отозвать",
      "capabilities",
    ],
  },

  // --- Узел: Вход с устройств ---
  {
    id: "nodes.devices",
    sectionId: "devices",
    scope: "node",
    scopeLabel: "Узел",
    nodeScoped: true,
    icon: "smartphone",
    label: "Вход с устройств и QR-код",
    description: "Вход с телефона по QR-коду и отзыв доступа браузеров.",
    keywords: [
      "телефон",
      "браузер",
      "браузеры",
      "вход",
      "устройства",
      "устройств",
      "подключить",
      "qr",
      "devices",
    ],
  },
]);

export function getSettingsSection(id: string): SettingCatalogSection | undefined {
  return SETTINGS_SECTIONS.find((section) => section.id === id);
}

function tokenizeQuery(query: string): readonly string[] {
  return query
    .trim()
    .toLowerCase()
    .split(/\s+/)
    .filter((token) => token.length > 0);
}

function matchesAllTokens(haystack: string, tokens: readonly string[]): boolean {
  const lower = haystack.toLowerCase();
  return tokens.every((token) => lower.includes(token));
}

function fieldHaystack(field: SettingCatalogField): string {
  const section = getSettingsSection(field.sectionId);
  return [
    field.label,
    field.description,
    field.scopeLabel,
    section?.title ?? "",
    ...field.keywords,
  ].join(" ");
}

export function findSettingsMatches(
  query: string,
  _hasActiveSession = false,
): readonly SettingCatalogField[] {
  const tokens = tokenizeQuery(query);
  if (tokens.length === 0) return SETTINGS_FIELDS;
  return SETTINGS_FIELDS.filter((field) =>
    matchesAllTokens(fieldHaystack(field), tokens),
  );
}

/**
 * Expands settings search hits per node when more than one node is connected,
 * so searching e.g. "прокси" or "jira agent-dev" routes straight to the target
 * node and field anchor.
 */
export function expandSettingsSearchMatches(
  query: string,
  nodes: readonly NodeInfo[],
  getNodeDisplayName: (node: NodeInfo) => string,
): readonly SettingsSearchHit[] {
  const tokens = tokenizeQuery(query);
  if (tokens.length === 0) return [];

  const multiNode = nodes.length > 1;
  const hits: SettingsSearchHit[] = [];

  for (const field of SETTINGS_FIELDS) {
    const section = getSettingsSection(field.sectionId);
    const sectionTitle = section?.title ?? "";
    const baseHaystack = fieldHaystack(field);

    if (multiNode && field.nodeScoped) {
      for (const node of nodes) {
        const displayName = getNodeDisplayName(node);
        const combined = `${baseHaystack} ${displayName} ${node.name} ${node.nodeId}`;
        if (!matchesAllTokens(combined, tokens)) continue;
        hits.push({
          key: `${field.id}@${node.nodeId}`,
          field,
          nodeId: node.nodeId,
          displayLabel: `${field.label} · ${displayName}`,
          sectionLabel: `${sectionTitle} · ${displayName}`,
        });
      }
      continue;
    }

    if (!matchesAllTokens(baseHaystack, tokens)) continue;
    hits.push({
      key: field.id,
      field,
      nodeId: null,
      displayLabel: field.label,
      sectionLabel: sectionTitle,
    });
  }

  return hits;
}
