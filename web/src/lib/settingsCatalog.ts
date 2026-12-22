import type { NodeInfo } from "../gen/client.js";
import type { IconName } from "./icons.js";

export type SettingsScopeKind = "interface" | "node";

export type SettingsPageId =
  | "agents"
  | "integrations"
  | "nodes"
  | "devices"
  | "display"
  | "delivery";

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
  | "busySubmitMode"
  | "actionGroupDefault"
  | "readingFont"
  | "readingFontSize"
  | "feedColumnWidth"
  | "notificationsEnabled"
  | "notificationEvents"
  | "notificationsSound"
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
  readonly group: "zavod" | "interface";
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
    id: "agents",
    group: "zavod",
    title: "Агенты",
    scope: "node",
    scopeLabel: "Узел",
    icon: "bot",
    resettable: true,
    description:
      "Режимы доступа, правила команд, параметры запуска, умолчания новой сессии и автогенерация названий.",
  },
  {
    id: "integrations",
    group: "zavod",
    title: "Интеграции",
    scope: "node",
    scopeLabel: "Узел",
    icon: "plug",
    resettable: false,
    description: "Трекеры Jira / Confluence через MCP и CLI GitHub / GitLab на выбранном узле.",
  },
  {
    id: "nodes",
    group: "zavod",
    title: "Узлы",
    scope: "node",
    scopeLabel: "Узел",
    icon: "server",
    resettable: false,
    description: "Машины Завода, их имя, иконка, цвет, версия и подключения равноправных узлов.",
  },
  {
    id: "devices",
    group: "zavod",
    title: "Вход с устройств",
    scope: "node",
    scopeLabel: "Узел",
    icon: "smartphone",
    resettable: false,
    description: "Подключённые браузеры и одноразовый вход с телефона по QR-коду.",
  },
  {
    id: "display",
    group: "interface",
    title: "Лента и чтение",
    scope: "interface",
    scopeLabel: "Интерфейс",
    icon: "type",
    resettable: true,
    description:
      "Шрифт, размер текста, ширина колонки и раскрытие шагов агента в ленте.",
  },
  {
    id: "delivery",
    group: "interface",
    title: "Ввод и уведомления",
    scope: "interface",
    scopeLabel: "Интерфейс",
    icon: "bell",
    resettable: true,
    description:
      "Поведение отправки во время ответа агента, системные уведомления, события и тихий звук.",
  },
]);

export const SETTINGS_FIELDS: readonly SettingCatalogField[] = Object.freeze([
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
      "Агент придумывает короткое название новой сессии и включает перегенерацию заголовка.",
    keywords: [
      "автогенерация",
      "автопереименование",
      "переименование",
      "перегенерировать",
      "название",
      "названия",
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
      "поручения",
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
    id: "nodes.atlassian",
    sectionId: "integrations",
    scope: "node",
    scopeLabel: "Узел",
    nodeScoped: true,
    icon: "plug",
    label: "Jira и Confluence",
    description: "Поиск и чтение задач и страниц через Zavod MCP.",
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
  {
    id: "nodes.identity",
    sectionId: "nodes",
    scope: "node",
    scopeLabel: "Узел",
    nodeScoped: true,
    icon: "server",
    label: "Имя, иконка и цвет узла",
    description: "Отображаемое имя, иконка и цвет узла в списке сессий и на всех браузерах.",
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
  {
    id: "readingFont",
    sectionId: "display",
    scope: "interface",
    scopeLabel: "Интерфейс",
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
    scope: "interface",
    scopeLabel: "Интерфейс",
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
    scope: "interface",
    scopeLabel: "Интерфейс",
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
    scope: "interface",
    scopeLabel: "Интерфейс",
    nodeScoped: false,
    icon: "list-tree",
    label: "Шаги агента в ленте",
    description: "Показывать группы шагов исполнителя свёрнутыми или развёрнутыми по умолчанию.",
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
    id: "busySubmitMode",
    sectionId: "delivery",
    scope: "interface",
    scopeLabel: "Интерфейс",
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
    id: "notificationsEnabled",
    sectionId: "delivery",
    scope: "interface",
    scopeLabel: "Интерфейс",
    nodeScoped: false,
    icon: "bell",
    label: "Системные уведомления",
    description:
      "Уведомления браузера, когда вкладка в фоне или окно не в фокусе, а в задаче произошло выбранное событие.",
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
    id: "notificationEvents",
    sectionId: "delivery",
    scope: "interface",
    scopeLabel: "Интерфейс",
    nodeScoped: false,
    icon: "bell",
    label: "О чём сообщать",
    description:
      "События для системных уведомлений и звука: ждёт ответа, ошибка, ход завершён.",
    keywords: [
      "события",
      "сообщать",
      "ждёт",
      "ответа",
      "ошибка",
      "ход",
      "завершён",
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
    sectionId: "delivery",
    scope: "interface",
    scopeLabel: "Интерфейс",
    nodeScoped: false,
    icon: "bell",
    label: "Тихий звуковой сигнал",
    description:
      "Короткий мягкий тон, когда вкладка в фоне или окно не в фокусе. Работает и без системных уведомлений.",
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
