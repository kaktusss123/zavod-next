import type { IconName } from "./icons.js";
import { matchesProjectQuery } from "./projectPaths.js";

export type ComposerTriggerChar = "@" | "/";

export interface CursorTriggerMatch {
  readonly trigger: ComposerTriggerChar;
  readonly start: number;
  readonly end: number;
  readonly query: string;
}

export type ComposerPopupItemKind = "project-path" | "local-file" | "command";

export interface ComposerPopupItem {
  readonly id: string;
  readonly kind: ComposerPopupItemKind;
  readonly icon: IconName;
  readonly label: string;
  readonly detail?: string;
  readonly badge?: string;
  readonly value?: string;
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
  readonly query: string;
  readonly canPickFile: boolean;
  readonly fileDisabledReason?: string;
  readonly openedByTrigger: boolean;
}

const AT_BOUNDARY_RE = /[\s([{"']/;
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

/**
 * Detects an active inline trigger token (such as `@query`) immediately before
 * the cursor. Ignores triggers embedded inside words (e.g. email addresses).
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
      const prev = i > 0 ? text[i - 1] : "";
      const validBoundary =
        i === 0 || (ch === "@" ? AT_BOUNDARY_RE.test(prev) : /\s/.test(prev));
      if (!validBoundary) return null;
      return {
        trigger: ch as ComposerTriggerChar,
        start: i,
        end: clamped,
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
      badge: "путь",
      value: project.path,
    });
  }

  const includeFileAction =
    !options.openedByTrigger || matchesLocalFileQuery(options.query);
  if (includeFileAction) {
    items.push({
      id: "action:local-file",
      kind: "local-file",
      icon: "paperclip",
      label: "Выбрать файл с устройства…",
      detail:
        options.mode === "draft"
          ? "Локальный выбор до создания сессии, загрузится при отправке."
          : "Сразу загружается в папку сессии на машине.",
      badge: options.mode === "draft" ? "черновик" : "на узел",
      disabled: !options.canPickFile,
      disabledReason: options.fileDisabledReason,
    });
  }

  return items;
}
