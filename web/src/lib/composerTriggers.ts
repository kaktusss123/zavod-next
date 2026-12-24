import type { Schemas } from "../gen/client.js";
import type { IconName } from "./icons.js";
import { matchesProjectQuery } from "./projectPaths.js";

export type ProjectFileMatch = Schemas["ProjectFileMatch"];
export type HarnessCommandItem = Schemas["HarnessCommandItem"];

export type ComposerTriggerChar = "@" | "/" | "$";

export interface CursorTriggerMatch {
  readonly trigger: ComposerTriggerChar;
  readonly start: number;
  readonly end: number;
  readonly query: string;
}

export type ComposerPopupItemKind =
  | "project-submenu"
  | "project-path"
  | "project-file"
  | "local-file"
  | "jira-link"
  | "mr-link"
  | "secret-files"
  | "command"
  | "harness-command"
  | "harness-skill";

export type ComposerCommandId = "new" | "model" | "access" | "projects" | "files";

export interface ComposerPopupItem {
  readonly id: string;
  readonly kind: ComposerPopupItemKind;
  readonly icon: IconName;
  readonly label: string;
  readonly detail?: string;
  readonly badge?: string;
  readonly value?: string;
  readonly commandId?: ComposerCommandId;
  readonly disabled?: boolean;
  readonly disabledReason?: string;
}

export interface ProjectPathSource {
  readonly path: string;
  readonly name?: string;
}

export interface BuildMaterialItemsOptions {
  readonly mode: "draft" | "session";
  readonly projects: readonly ProjectPathSource[];
  readonly projectFiles?: readonly ProjectFileMatch[];
  readonly query: string;
  readonly canPickFile: boolean;
  readonly fileDisabledReason?: string;
  readonly openedByTrigger: boolean;
  readonly includeSecretFiles?: boolean;
  readonly canManageSecrets?: boolean;
  readonly secretsDisabledReason?: string;
  readonly selectedSecretCount?: number;
  readonly includeEmptyProjectRow?: boolean;
  readonly jiraConnected?: boolean | null;
}

export interface BuildCommandItemsOptions {
  readonly mode: "draft" | "session";
  readonly query: string;
  readonly harnessCommands?: readonly HarnessCommandItem[];
  readonly canOpenModel: boolean;
  readonly newSessionDisabledReason?: string;
  readonly modelDisabledReason?: string;
  readonly canOpenAccess: boolean;
  readonly accessDisabledReason?: string;
  readonly showProjects: boolean;
  readonly canOpenProjects: boolean;
  readonly projectsDisabledReason?: string;
  readonly canPickFile: boolean;
  readonly fileDisabledReason?: string;
}

export interface BuildSkillItemsOptions {
  readonly query: string;
  readonly harnessCommands?: readonly HarnessCommandItem[];
}

const INLINE_TRIGGER_BOUNDARY_RE = /[\s([{"']/;
const TOKEN_END_STOP_RE = /[\s)\]}",;!?'`]/;
const TRAILING_PUNCT_RE = /[.,;:!?)\]}"'`]/;
const EXACT_SLASH_TOKEN_RE = /^\/[^\s/]+$/;

const LOCAL_FILE_KEYWORDS = [
  "файл",
  "вложение",
  "загрузить",
  "прикрепить",
  "file",
  "attach",
  "upload",
  "local",
];

interface AppCommandSpec {
  readonly id: ComposerCommandId;
  readonly command: string;
  readonly aliases: readonly string[];
  readonly keywords: readonly string[];
}

const APP_COMMAND_SPECS: readonly AppCommandSpec[] = [
  {
    id: "new",
    command: "/new",
    aliases: ["/new"],
    keywords: ["new", "новая", "сессия"],
  },
  {
    id: "model",
    command: "/model",
    aliases: ["/model", "/models", "/модель", "/рассуждение"],
    keywords: ["model", "models", "thinking", "harness", "модель", "рассуждение", "среда"],
  },
  {
    id: "access",
    command: "/access",
    aliases: ["/access", "/permission", "/permissions", "/доступ", "/права"],
    keywords: ["access", "permission", "permissions", "доступ", "права", "режим"],
  },
  {
    id: "projects",
    command: "/projects",
    aliases: ["/projects", "/project", "/проекты", "/проект"],
    keywords: ["projects", "project", "workspace", "folder", "проект", "проекты", "папка"],
  },
  {
    id: "files",
    command: "/files",
    aliases: ["/files", "/file", "/attach", "/upload", "/файлы", "/файл"],
    keywords: ["files", "file", "attach", "upload", "файл", "файлы", "вложение", "загрузить"],
  },
];

export const UNAVAILABLE_COMMANDS_NOTE =
  "Каталог команд среды недоступен в этой версии — показаны только команды приложения.";

/**
 * Detects an active inline trigger token (`@query`, `$query`, or leading `/query`)
 * around the cursor. Searches by the prefix before the cursor while computing
 * `[start, end)` across the entire token so mid-token selection replaces the full
 * token without leaving a stray tail or swallowing surrounding punctuation.
 *
 * Rejects embedded `@`/`$` (emails, identifiers), mid-phrase `/`, URLs, and
 * multi-segment paths such as `/usr/local/bin` or `$HOME/bin`.
 */
export function findCursorTrigger(
  text: string,
  cursor: number,
  triggers: readonly ComposerTriggerChar[] = ["@"],
): CursorTriggerMatch | null {
  if (triggers.length === 0) return null;
  const clamped = Math.max(0, Math.min(text.length, cursor));
  for (let i = clamped - 1; i >= 0; i -= 1) {
    const ch = text[i];
    if (/\s/.test(ch)) return null;
    if (triggers.includes(ch as ComposerTriggerChar)) {
      const trigger = ch as ComposerTriggerChar;
      if (trigger === "@" || trigger === "$") {
        const prev = i > 0 ? text[i - 1] : "";
        const validBoundary = i === 0 || INLINE_TRIGGER_BOUNDARY_RE.test(prev);
        if (!validBoundary) continue;
      } else {
        // Slash commands are recognized only at the leading position of the message.
        // Keep scanning left so paths inside `@dir/file` still match their leading `@`.
        const before = text.slice(0, i);
        if (before.length > 0 && !/^\s+$/.test(before)) continue;
      }

      let end = clamped;
      while (end < text.length && !TOKEN_END_STOP_RE.test(text[end])) {
        end += 1;
      }
      while (end > clamped && TRAILING_PUNCT_RE.test(text[end - 1])) {
        end -= 1;
      }

      const fullBody = text.slice(i + 1, end);
      if ((trigger === "/" || trigger === "$") && fullBody.includes("/")) {
        // Multi-segment path like `/usr/local/bin` or `$HOME/bin` is never a command or skill.
        return null;
      }

      return {
        trigger,
        start: i,
        end,
        query: text.slice(i + 1, clamped),
      };
    }
  }
  return null;
}

/**
 * Replaces `[start, end)` in `text` with `replacement` and returns the updated
 * string along with the cursor position immediately after the replacement.
 */
export function replaceTextRange(
  text: string,
  start: number,
  end: number,
  replacement: string,
): { readonly text: string; readonly cursor: number } {
  const safeStart = Math.max(0, Math.min(text.length, start));
  const safeEnd = Math.max(safeStart, Math.min(text.length, end));
  const next = `${text.slice(0, safeStart)}${replacement}${text.slice(safeEnd)}`;
  return { text: next, cursor: safeStart + replacement.length };
}

/**
 * Removes a leading `/command` token and at most one immediately following
 * horizontal space so remaining draft text stays cleanly formatted.
 */
export function removeLeadingCommandToken(
  text: string,
  start: number,
  end: number,
): { readonly text: string; readonly cursor: number } {
  const safeStart = Math.max(0, Math.min(text.length, start));
  let safeEnd = Math.max(safeStart, Math.min(text.length, end));
  if (safeEnd < text.length && text[safeEnd] === " ") {
    safeEnd += 1;
  }
  return replaceTextRange(text, safeStart, safeEnd, "");
}

/**
 * Formats a real project path as a Markdown inline code span in backticks
 * without altering the path bytes.
 */
export function formatBacktickPath(path: string): string {
  let maxRun = 0;
  let current = 0;
  for (let i = 0; i < path.length; i += 1) {
    if (path[i] === "`") {
      current += 1;
      if (current > maxRun) maxRun = current;
    } else {
      current = 0;
    }
  }
  const fence = "`".repeat(maxRun + 1);
  if (path.startsWith("`") || path.endsWith("`")) {
    return `${fence} ${path} ${fence}`;
  }
  return `${fence}${path}${fence}`;
}

function pathBasename(path: string): string {
  if (path === "/") return "/";
  const parts = path.split("/").filter(Boolean);
  return parts[parts.length - 1] ?? path;
}

function matchesLocalFileQuery(query: string): boolean {
  const needle = query.trim().toLowerCase();
  if (!needle) return true;
  return LOCAL_FILE_KEYWORDS.some((kw) => kw.includes(needle) || needle.includes(kw));
}

/**
 * Builds material picker options from real selected/allowed project paths and
 * the local file upload action. Never invents or expands directory permissions.
 */
export function buildMaterialPopupItems(
  options: BuildMaterialItemsOptions,
): ComposerPopupItem[] {
  const items: ComposerPopupItem[] = [];
  const seen = new Set<string>();
  const needle = options.query.trim().toLowerCase();

  if (!options.openedByTrigger) {
    items.push({
      id: "action:project-submenu",
      kind: "project-submenu",
      icon: "folder",
      label: "Файл из проекта",
      detail:
        options.projects.length > 0
          ? "Вставить путь к файлу в сообщение"
          : "Сначала выберите проект",
      disabled: options.projects.length === 0,
    });
  } else {
    const fileMatches = options.projectFiles ?? [];
    const distinctProjects = new Set<string>();
    for (const p of options.projects) {
      const n = p.name?.trim() || pathBasename(p.path);
      if (n) distinctProjects.add(n);
    }
    for (const file of fileMatches) {
      if (file.projectName) distinctProjects.add(file.projectName);
    }
    const multiProject = options.projects.length > 1 || distinctProjects.size > 1;
    for (const file of fileMatches) {
      const insertValue = multiProject
        ? `${file.projectName}/${file.path}`
        : file.path;
      const key = `file:${file.fullPath || `${file.projectName}:${file.path}`}`;
      if (seen.has(key)) continue;
      seen.add(key);
      const slashIdx = file.path.lastIndexOf("/");
      const fileName = slashIdx >= 0 ? file.path.slice(slashIdx + 1) : file.path;
      const dirPart = slashIdx >= 0 ? file.path.slice(0, slashIdx) : "";
      items.push({
        id: key,
        kind: "project-file",
        icon: "file-text",
        label: fileName,
        detail: dirPart || file.projectName,
        badge: multiProject ? file.projectName : undefined,
        value: insertValue,
      });
    }

    for (const project of options.projects) {
      if (!project.path || seen.has(project.path)) continue;
      seen.add(project.path);
      const label = project.name?.trim() || pathBasename(project.path);
      const matches =
        !needle ||
        matchesProjectQuery(project.path, needle) ||
        label.toLowerCase().includes(needle);
      if (!matches) continue;
      items.push({
        id: `project:${project.path}`,
        kind: "project-path",
        icon: "folder",
        label,
        detail: project.path,
        badge: "проект",
        value: project.path,
      });
    }
  }

  const includeFileAction =
    !options.openedByTrigger || matchesLocalFileQuery(options.query);
  if (includeFileAction) {
    items.push({
      id: "action:local-file",
      kind: "local-file",
      icon: "paperclip",
      label: "Файл с устройства",
      detail: "Прикрепить к сообщению",
      disabled: !options.canPickFile,
      disabledReason: options.fileDisabledReason,
    });
  }

  if (!options.openedByTrigger) {
    items.push(
      {
        id: "action:jira-link",
        kind: "jira-link",
        icon: "circle-dot",
        label: "Задача Jira",
        detail:
          options.jiraConnected === false
            ? "Подключить в настройках"
            : "По номеру, названию или ссылке",
      },
      {
        id: "action:mr-link",
        kind: "mr-link",
        icon: "external-link",
        label: "Ссылка на MR или PR",
        detail: "Только ссылка, без загрузки кода",
      },
    );
  }

  if (options.includeSecretFiles && options.mode === "session" && !options.openedByTrigger) {
    const selectedCount = options.selectedSecretCount ?? 0;
    items.push({
      id: "action:secret-files",
      kind: "secret-files",
      icon: "lock-keyhole",
      label: "Секретные файлы…",
      detail:
        selectedCount > 0
          ? `Выбрано: ${selectedCount}`
          : "Ключ или конфиг без показа в ленте",
      disabled: options.canManageSecrets === false,
      disabledReason: options.secretsDisabledReason,
    });
  }

  return items;
}

function matchesCommandQuery(
  spec: AppCommandSpec,
  label: string,
  detail: string,
  query: string,
): boolean {
  const needle = query.trim().toLowerCase();
  if (!needle) return true;
  const cmdName = spec.command.slice(1).toLowerCase();
  if (cmdName.includes(needle)) return true;
  if (label.toLowerCase().includes(needle)) return true;
  if (detail.toLowerCase().includes(needle)) return true;
  return (
    spec.keywords.some((kw) => kw.includes(needle)) ||
    spec.aliases.some((alias) => alias.slice(1).toLowerCase().includes(needle))
  );
}

/**
 * Builds supported application-level `/` commands. Only exposes real menus and
 * actions implemented in the app, clearly explaining who handles the command
 * and how the token/input is affected.
 */
export function buildCommandPopupItems(
  options: BuildCommandItemsOptions,
): ComposerPopupItem[] {
  const all: ComposerPopupItem[] = [
    {
      id: "cmd:model",
      kind: "command",
      commandId: "model",
      icon: "sparkles",
      label: "/model — Модель и рассуждение",
      detail: "Приложение: откроет меню модели и глубины рассуждения",
      badge: "приложение",
      disabled: !options.canOpenModel,
      disabledReason: options.modelDisabledReason,
    },
    {
      id: "cmd:access",
      kind: "command",
      commandId: "access",
      icon: "shield",
      label: "/access — Режим доступа",
      detail: "Приложение: откроет меню режима доступа",
      badge: "приложение",
      disabled: !options.canOpenAccess,
      disabledReason: options.accessDisabledReason,
    },
  ];

  if (options.showProjects) {
    all.push({
      id: "cmd:projects",
      kind: "command",
      commandId: "projects",
      icon: "folder",
      label: "/projects — Проекты",
      detail:
        options.mode === "draft"
          ? "Приложение: откроет выбор проектов запуска"
          : "Приложение: откроет вкладку «Проекты» в деталях сессии",
      badge: "приложение",
      disabled: !options.canOpenProjects,
      disabledReason: options.projectsDisabledReason,
    });
  }

  all.push({
    id: "cmd:files",
    kind: "command",
    commandId: "files",
    icon: "paperclip",
    label: "/files — Прикрепить файл",
    detail:
      options.mode === "draft"
        ? "Приложение: выбрать файл с устройства (загрузится при отправке)"
        : "Приложение: выбрать файл с устройства для загрузки в сессию",
    badge: "приложение",
    disabled: !options.canPickFile,
    disabledReason: options.fileDisabledReason,
  });

  if (options.mode === "session") {
    all.push({
      id: "cmd:new",
      kind: "command",
      commandId: "new",
      icon: "plus",
      label: "/new — Новая сессия",
      detail: "Приложение: откроет форму с проектами, задачей и настройками текущей сессии",
      badge: "приложение",
      disabled: options.newSessionDisabledReason !== undefined,
      disabledReason: options.newSessionDisabledReason,
    });
  }

  const specById = new Map(APP_COMMAND_SPECS.map((s) => [s.id, s]));
  const appItems = all.filter((item) => {
    const spec = item.commandId ? specById.get(item.commandId) : undefined;
    if (!spec) return false;
    return matchesCommandQuery(spec, item.label, item.detail ?? "", options.query);
  });

  const needle = options.query.trim().toLowerCase();
  const scoredHarness: Array<{ readonly item: ComposerPopupItem; readonly score: number; readonly order: number }> = [];
  const rawHarness = options.harnessCommands ?? [];
  for (let idx = 0; idx < rawHarness.length; idx += 1) {
    const hc = rawHarness[idx]!;
    if (hc.kind === "skill") continue;
    const cmdLower = hc.command.toLowerCase();
    if (options.mode === "session" && cmdLower === "/new") continue;
    const cmdBare =
      cmdLower.startsWith("/") || cmdLower.startsWith("$")
        ? cmdLower.slice(1)
        : cmdLower;
    const nameLower = hc.name.toLowerCase();
    const descLower = (hc.description ?? "").toLowerCase();
    const hintLower = hc.actionHint.toLowerCase();

    let score = 0;
    if (!needle) {
      score = 100;
    } else if (cmdBare === needle || nameLower === needle || cmdLower === needle) {
      score = 1000;
    } else if (cmdBare.startsWith(needle) || nameLower.startsWith(needle)) {
      score = 800;
    } else if (cmdBare.includes(needle) || nameLower.includes(needle)) {
      score = 500;
    } else if (descLower.includes(needle) || hintLower.includes(needle)) {
      score = 200;
    } else {
      continue;
    }

    scoredHarness.push({
      score,
      order: idx,
      item: {
        id: `harness:${hc.source}:${hc.command}`,
        kind: "harness-command",
        icon: hc.kind === "prompt" ? "file-text" : "terminal",
        label: hc.command,
        detail: hc.description || `${hc.ownerLabel}: ${hc.actionHint}`,
        badge: `${hc.ownerLabel} · ${hc.actionHint}`,
        value: hc.command,
      },
    });
  }
  if (needle) {
    scoredHarness.sort((a, b) => (b.score !== a.score ? b.score - a.score : a.order - b.order));
  }

  return [...appItems, ...scoredHarness.map((entry) => entry.item)];
}

/**
 * Builds `$` skill autocomplete items across all harnesses. Inserts a uniform
 * `$<name>` mention anywhere in the message without forcing harness-specific
 * slash expansion.
 */
export function buildSkillPopupItems(
  options: BuildSkillItemsOptions,
): ComposerPopupItem[] {
  const needle = options.query.trim().toLowerCase();
  const seen = new Set<string>();
  const scored: Array<{
    readonly item: ComposerPopupItem;
    readonly score: number;
    readonly order: number;
  }> = [];
  const rawHarness = options.harnessCommands ?? [];

  for (let idx = 0; idx < rawHarness.length; idx += 1) {
    const hc = rawHarness[idx]!;
    if (hc.kind !== "skill") continue;
    const rawName = hc.name.trim();
    if (!rawName) continue;
    const bareName = rawName.startsWith("$") ? rawName.slice(1) : rawName;
    if (!bareName) continue;
    const nameLower = bareName.toLowerCase();
    if (seen.has(nameLower)) continue;
    seen.add(nameLower);

    const token = `$${bareName}`;
    const tokenLower = token.toLowerCase();
    const descLower = (hc.description ?? "").toLowerCase();

    let score = 0;
    if (!needle) {
      score = 100;
    } else if (nameLower === needle || tokenLower === needle) {
      score = 1000;
    } else if (nameLower.startsWith(needle)) {
      score = 800;
    } else if (nameLower.includes(needle)) {
      score = 500;
    } else if (descLower.includes(needle)) {
      score = 200;
    } else {
      continue;
    }

    const skillKindLabel = hc.source === "project" ? "навык проекта" : "навык";
    const badge = hc.ownerLabel
      ? `${hc.ownerLabel} · ${skillKindLabel}`
      : skillKindLabel;

    scored.push({
      score,
      order: idx,
      item: {
        id: `skill:${hc.source}:${bareName}`,
        kind: "harness-skill",
        icon: "sparkles",
        label: token,
        detail:
          hc.description ||
          (hc.ownerLabel ? `${hc.ownerLabel}: ${skillKindLabel}` : skillKindLabel),
        badge,
        value: token,
      },
    });
  }

  if (needle) {
    scored.sort((a, b) => (b.score !== a.score ? b.score - a.score : a.order - b.order));
  }

  return scored.map((entry) => entry.item);
}

/**
 * Matches an exact standalone recognized application command (e.g. `/model`)
 * so submitting it after closing the popup executes the app command locally
 * instead of sending it to the executor. Ignores paths, URLs, unknown commands,
 * and multi-word prose.
 */
export function matchExactAppCommand(
  text: string,
  availableCommands: readonly ComposerPopupItem[],
): ComposerPopupItem | null {
  const trimmed = text.trim();
  if (!EXACT_SLASH_TOKEN_RE.test(trimmed)) return null;
  const normalized = trimmed.toLowerCase();
  const matchedSpec = APP_COMMAND_SPECS.find((spec) =>
    spec.aliases.includes(normalized),
  );
  if (!matchedSpec) return null;
  if (matchedSpec.id === "new" && !availableCommands.some((item) => item.commandId === "new")) {
    return null;
  }
  return (
    availableCommands.find((item) => item.commandId === matchedSpec.id) ?? {
      id: `cmd:${matchedSpec.id}`,
      kind: "command",
      commandId: matchedSpec.id,
      icon: "folder",
      label: matchedSpec.command,
      disabled: true,
      disabledReason: "Команда недоступна на этом экране.",
    }
  );
}
