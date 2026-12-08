export type SettingsScopeKind = "browser" | "session" | "node";

export type SettingsSectionId = "delivery" | "display" | "session" | "nodes";

export type LocalPreferenceFieldId = "busySubmitMode" | "actionGroupDefault";

export interface SettingCatalogField {
  readonly id: string;
  readonly sectionId: SettingsSectionId;
  readonly scope: SettingsScopeKind;
  readonly scopeLabel: string;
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
  readonly resettable: boolean;
  readonly description: string;
}

export const SETTINGS_SECTIONS: readonly SettingCatalogSection[] = Object.freeze([
  {
    id: "delivery",
    title: "Отправка",
    scope: "browser",
    scopeLabel: "Этот браузер",
    resettable: true,
    description:
      "Обычный способ отправки сообщений во время работы агента. Разовый выбор в поле ввода не меняет настройку.",
  },
  {
    id: "display",
    title: "Отображение и лента",
    scope: "browser",
    scopeLabel: "Этот браузер",
    resettable: true,
    description:
      "Локальные предпочтения показа ленты в этом браузере. Явное раскрытие или сворачивание в разговоре имеет приоритет.",
  },
  {
    id: "session",
    title: "Текущая сессия",
    scope: "session",
    scopeLabel: "Сессия",
    resettable: false,
    description:
      "Параметры активной задачи на её узле: модель, глубина рассуждения и режим доступа.",
  },
  {
    id: "nodes",
    title: "Машины и подключения",
    scope: "node",
    scopeLabel: "Узел",
    resettable: false,
    description:
      "Подтверждённые узлы, их состояние, возможности и управление подключениями. Редактирование глобальной конфигурации узла в пилоте отсутствует.",
  },
]);

export const SETTINGS_FIELDS: readonly SettingCatalogField[] = Object.freeze([
  {
    id: "busySubmitMode",
    sectionId: "delivery",
    scope: "browser",
    scopeLabel: "Этот браузер",
    label: "Отправка во время работы",
    description: "Уточнить текущий ход (steer) или поставить сообщение в очередь (queue).",
    keywords: ["steer", "queue", "отправка", "очередь", "уточнить", "delivery", "busy"],
    localField: "busySubmitMode",
  },
  {
    id: "actionGroupDefault",
    sectionId: "display",
    scope: "browser",
    scopeLabel: "Этот браузер",
    label: "Раскрытие групп действий по умолчанию",
    description: "Показывать группы шагов исполнителя свёрнутыми или развёрнутыми по умолчанию.",
    keywords: ["лента", "раскрытие", "шаги", "действия", "x-ray", "collapsed", "expanded", "display"],
    localField: "actionGroupDefault",
  },
  {
    id: "session.modelId",
    sectionId: "session",
    scope: "session",
    scopeLabel: "Сессия",
    label: "Модель сессии",
    description: "Модель, сохранённая для текущей открытой сессии.",
    keywords: ["model", "модель", "сессия", "llm"],
    requiresActiveSession: true,
  },
  {
    id: "session.thinkingLevel",
    sectionId: "session",
    scope: "session",
    scopeLabel: "Сессия",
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
    label: "Машины, возможности и подключения",
    description: "Список известных узлов с ID, возможностями, актуальностью и переходом к подключениям.",
    keywords: ["nodes", "peers", "машины", "узлы", "подключения", "capabilities"],
  },
]);

export function getSettingsSection(id: string): SettingCatalogSection | undefined {
  return SETTINGS_SECTIONS.find((section) => section.id === id);
}

export function getSettingsFieldsForSection(
  sectionId: SettingsSectionId,
): readonly SettingCatalogField[] {
  return SETTINGS_FIELDS.filter((field) => field.sectionId === sectionId);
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
