import type { IconName } from "./icons.js";

export type SettingsScopeKind = "browser" | "session" | "node";

export type SettingsSectionId =
  | "delivery"
  | "display"
  | "session"
  | "nodes"
  | "updates"
  | "peers";

export type LocalPreferenceFieldId =
  | "busySubmitMode"
  | "actionGroupDefault"
  | "readingFont"
  | "readingFontSize"
  | "feedColumnWidth"
  | "notificationsEnabled"
  | "notificationsSound"
  | "harnessDefaultModes"
  | "permissionRules";

export interface SettingCatalogField {
  readonly id: string;
  readonly sectionId: SettingsSectionId;
  readonly scope: SettingsScopeKind;
  readonly scopeLabel: string;
  readonly icon: IconName;
  readonly label: string;
  readonly description: string;
  readonly keywords: readonly string[];
  readonly localField?: LocalPreferenceFieldId;
  readonly requiresActiveSession?: boolean;
}

export interface SettingCatalogSection {
  readonly id: SettingsSectionId;
  readonly title: string;
  readonly scope: SettingsScopeKind;
  readonly scopeLabel: string;
  readonly icon: IconName;
  readonly resettable: boolean;
  readonly description: string;
}

export const SETTINGS_SECTIONS: readonly SettingCatalogSection[] = Object.freeze([
  {
    id: "delivery",
    title: "Общие",
    scope: "browser",
    scopeLabel: "Этот браузер",
    icon: "sliders-horizontal",
    resettable: true,
    description:
      "Обычный способ отправки сообщений во время работы агента и раскрытие действий в ленте для этого браузера.",
  },
  {
    id: "display",
    title: "Оформление",
    scope: "browser",
    scopeLabel: "Этот браузер",
    icon: "type",
    resettable: true,
    description:
      "Параметры оформления, плотности интерфейса и отображения ленты в этом браузере.",
  },
  {
    id: "session",
    title: "Доступ",
    scope: "session",
    scopeLabel: "Этот браузер",
    icon: "shield-check",
    resettable: true,
    description:
      "Режим доступа и параметры активной задачи на её узле: модель, глубина рассуждения и права.",
  },
  {
    id: "nodes",
    title: "Узлы",
    scope: "node",
    scopeLabel: "Узел",
    icon: "server",
    resettable: false,
    description:
      "Подтверждённые узлы, их состояние, возможности и управление подключениями.",
  },
  {
    id: "updates",
    title: "Обновления",
    scope: "node",
    scopeLabel: "Сеть",
    icon: "download",
    resettable: false,
    description: "Проверка версий, каналы stable/edge и обновление узлов Завода.",
  },
  {
    id: "peers",
    title: "Подключения",
    scope: "node",
    scopeLabel: "Сеть",
    icon: "network",
    resettable: false,
    description: "Связи равноправных узлов, приглашения и отзыв доступа.",
  },
]);

export const SETTINGS_FIELDS: readonly SettingCatalogField[] = Object.freeze([
  {
    id: "busySubmitMode",
    sectionId: "delivery",
    scope: "node",
    scopeLabel: "Синхронизируется",
    icon: "corner-down-left",
    label: "Отправка во время работы",
    description: "Уточнить текущий ход (steer) или поставить сообщение в очередь (queue).",
    keywords: ["steer", "queue", "отправка", "очередь", "уточнить", "delivery", "busy", "общие"],
    localField: "busySubmitMode",
  },
  {
    id: "actionGroupDefault",
    sectionId: "delivery",
    scope: "node",
    scopeLabel: "Синхронизируется",
    icon: "settings",
    label: "Действия в ленте",
    description: "Показывать группы шагов исполнителя свёрнутыми или развёрнутыми по умолчанию.",
    keywords: [
      "лента",
      "раскрытие",
      "шаги",
      "действия",
      "x-ray",
      "collapsed",
      "expanded",
      "display",
      "оформление",
      "общие",
    ],
    localField: "actionGroupDefault",
  },
  {
    id: "notificationsEnabled",
    sectionId: "delivery",
    scope: "node",
    scopeLabel: "Синхронизируется",
    icon: "bell",
    label: "Уведомления в фоне",
    description:
      "Системные уведомления браузера и тихий звук, когда в свёрнутой вкладке агент ждёт ответа или возникла ошибка.",
    keywords: [
      "уведомления",
      "нотификации",
      "звук",
      "фон",
      "вкладка",
      "alert",
      "bell",
      "notifications",
      "sound",
      "общие",
    ],
    localField: "notificationsEnabled",
  },
  {
    id: "readingFont",
    sectionId: "display",
    scope: "node",
    scopeLabel: "Синхронизируется",
    icon: "type",
    label: "Шрифт ответов",
    description:
      "Гарнитура текста сообщений и ответов агента в ленте: Системный, Avenir Next или Моноширинный.",
    keywords: [
      "текст",
      "оформление",
      "отображение",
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
    scope: "node",
    scopeLabel: "Синхронизируется",
    icon: "type",
    label: "Размер шрифта ответов",
    description: "Размер текста сообщений и ответов в ленте: от 13 до 18 px.",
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
    ],
    localField: "readingFontSize",
  },
  {
    id: "feedColumnWidth",
    sectionId: "display",
    scope: "node",
    scopeLabel: "Синхронизируется",
    icon: "sliders-horizontal",
    label: "Ширина колонки ленты",
    description:
      "Максимальная ширина центральной колонки диалога: Узкая, Обычная, Широкая или Во всю ширину.",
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
    ],
    localField: "feedColumnWidth",
  },
  {
    id: "harnessDefaultModes",
    sectionId: "session",
    scope: "node",
    scopeLabel: "Синхронизируется",
    icon: "shield-check",
    label: "Режимы доступа для новых сессий",
    description:
      "Режим доступа по умолчанию для codex, agy и pi при запуске новых сессий.",
    keywords: [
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
    sectionId: "session",
    scope: "node",
    scopeLabel: "Синхронизируется",
    icon: "shield-check",
    label: "Правила разрешений",
    description:
      "Правила Shared для agy и шаблоны разрешений Завода для других сред на узле.",
    keywords: [
      "правила",
      "shared",
      "ask",
      "allow",
      "deny",
      "разрешения",
      "запреты",
      "permissions",
      "rules",
      "доступ",
      "codex",
      "agy",
      "pi",
    ],
    localField: "permissionRules",
  },
  {
    id: "session.modelId",
    sectionId: "session",
    scope: "session",
    scopeLabel: "Сессия",
    icon: "sparkles",
    label: "Модель сессии",
    description: "Модель, сохранённая для текущей открытой сессии.",
    keywords: ["model", "модель", "сессия", "llm", "оформление"],
    requiresActiveSession: true,
  },
  {
    id: "session.thinkingLevel",
    sectionId: "session",
    scope: "session",
    scopeLabel: "Сессия",
    icon: "sliders-horizontal",
    label: "Глубина рассуждения",
    description: "Уровень рассуждения (thinking), сохранённый для текущей сессии.",
    keywords: ["thinking", "глубина", "рассуждение", "reasoning", "low", "medium", "high"],
    requiresActiveSession: true,
  },
  {
    id: "session.permissionMode",
    sectionId: "session",
    scope: "session",
    scopeLabel: "Сессия",
    icon: "shield-check",
    label: "Режим доступа сессии",
    description: "Политика доступа текущей сессии на узле-владельце.",
    keywords: ["permission", "доступ", "режим", "sandbox", "авто"],
    requiresActiveSession: true,
  },
  {
    id: "nodes.connections",
    sectionId: "nodes",
    scope: "node",
    scopeLabel: "Узел",
    icon: "server",
    label: "Подключение узлов",
    description: "Список известных узлов с ID, возможностями, актуальностью и переходом к подключениям.",
    keywords: ["nodes", "peers", "машины", "узлы", "подключение", "подключения", "capabilities"],
  },
  {
    id: "nodes.devices",
    sectionId: "nodes",
    scope: "node",
    scopeLabel: "Узел",
    icon: "shield-check",
    label: "Устройства",
    description: "Вход с телефона по QR-коду и отзыв доступа браузеров.",
    keywords: ["телефон", "браузер", "вход", "устройства", "подключить", "qr"],
  },
  {
    id: "nodes.identity",
    sectionId: "nodes",
    scope: "node",
    scopeLabel: "Узел",
    icon: "server",
    label: "Имя и иконка узла",
    description: "Отображаемое имя и иконка узла во всех подключённых браузерах.",
    keywords: ["имя", "иконка", "значок", "псевдоним", "узла", "node", "icon", "name"],
  },
  {
    id: "nodes.autoRename",
    sectionId: "nodes",
    scope: "node",
    scopeLabel: "Узел",
    icon: "sparkles",
    label: "Автопереименование сессий",
    description:
      "Автоматическое название новой сессии по первому сообщению и перегенерация заголовка выбранной моделью на узле.",
    keywords: [
      "автопереименование",
      "переименование",
      "перегенерировать",
      "название",
      "заголовок",
      "имя",
      "сессия",
      "модель",
      "auto-rename",
      "autorename",
      "rename",
      "title",
      "regenerate",
      "llm",
    ],
  },
  {
    id: "nodes.harnessLaunch",
    sectionId: "nodes",
    scope: "node",
    scopeLabel: "Узел",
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
      "agy",
      "codex",
      "pi",
    ],
  },
  {
    id: "nodes.atlassian",
    sectionId: "nodes",
    scope: "node",
    scopeLabel: "Узел",
    icon: "server",
    label: "Jira и Confluence",
    description: "Поиск и чтение задач и страниц через Zavod MCP.",
    keywords: ["jira", "confluence", "atlassian", "cloud", "data center", "mcp", "джира", "конфлюенс", "токен", "интеграции"],
  },
  {
    id: "nodes.forgeIntegrations",
    sectionId: "nodes",
    scope: "node",
    scopeLabel: "Узел",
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
]);

export function getSettingsSection(id: string): SettingCatalogSection | undefined {
  return SETTINGS_SECTIONS.find((section) => section.id === id);
}

export function findSettingsMatches(
  query: string,
  hasActiveSession: boolean,
): readonly SettingCatalogField[] {
  const needle = query.trim().toLowerCase();
  const available = SETTINGS_FIELDS.filter(
    (field) => !field.requiresActiveSession || hasActiveSession,
  );
  if (!needle) return available;

  return available.filter((field) => {
    const section = getSettingsSection(field.sectionId);
    const haystack = [
      field.label,
      field.description,
      field.scopeLabel,
      section?.title ?? "",
      ...field.keywords,
    ]
      .join(" ")
      .toLowerCase();
    return haystack.includes(needle);
  });
}
