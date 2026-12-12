import type { ProjectRef, Schemas } from "../gen/client.js";

export type DiffFile = Schemas["DiffFile"];
export type DiffMode = Schemas["DiffMode"];
export type DiffCommit = Schemas["DiffCommit"];

const HEX_SHA_RE = /^[0-9a-f]{12,64}$/i;

export function formatShortRef(ref: string | null | undefined): string {
  const trimmed = (ref ?? "").trim();
  if (!trimmed) return "";
  if (HEX_SHA_RE.test(trimmed)) return trimmed.slice(0, 7);
  return trimmed;
}

export function diffFileKey(
  file: Pick<DiffFile, "projectName" | "path" | "staged"> & {
    readonly status?: DiffFile["status"];
  },
  rootKey?: string,
): string {
  const side = file.status === "untracked" ? 2 : file.staged ? 1 : 0;
  if (rootKey) {
    return JSON.stringify([rootKey, file.projectName, file.path, side]);
  }
  return JSON.stringify([file.projectName, file.path, side]);
}

export function projectRootKey(project: Pick<ProjectRef, "bindingId" | "canonicalPath" | "name"> | undefined): string {
  if (!project) return "";
  return project.bindingId || project.canonicalPath || project.name;
}

export function createDiffKeySet(
  files: readonly DiffFile[] = [],
  resolveRootKey?: (file: DiffFile) => string,
): Set<string> {
  const seen = new Set<string>();
  for (const file of files) {
    seen.add(diffFileKey(file, resolveRootKey?.(file)));
  }
  return seen;
}

export function appendUniqueDiffFiles(
  target: DiffFile[],
  seen: Set<string>,
  incoming: readonly DiffFile[],
  resolveRootKey?: (file: DiffFile) => string,
): boolean {
  for (const file of incoming) {
    const key = diffFileKey(file, resolveRootKey?.(file));
    if (seen.has(key)) return false;
    seen.add(key);
    target.push(file);
  }
  return true;
}

export interface DiffSummaryCounts {
  readonly uniquePaths: number;
  readonly stagedEntries: number;
  readonly unstagedEntries: number;
  readonly untrackedEntries: number;
}

/**
 * Counts unique paths per project without summing line counts across
 * staged and unstaged entries, because cancelling index/worktree edits
 * cannot be added into a combined net total.
 */
export function summarizeDiffFiles(files: readonly DiffFile[]): DiffSummaryCounts {
  const uniquePaths = new Set<string>();
  let stagedEntries = 0;
  let unstagedEntries = 0;
  let untrackedEntries = 0;

  for (const file of files) {
    uniquePaths.add(`${file.projectName}\u0000${file.path}`);
    if (file.status === "untracked") {
      untrackedEntries += 1;
    } else if (file.staged) {
      stagedEntries += 1;
    } else {
      unstagedEntries += 1;
    }
  }

  return {
    uniquePaths: uniquePaths.size,
    stagedEntries,
    unstagedEntries,
    untrackedEntries,
  };
}

export function matchesDiffPathFilter(file: DiffFile, query: string): boolean {
  const needle = query.trim().toLowerCase();
  if (!needle) return true;
  if (file.path.toLowerCase().includes(needle)) return true;
  if (file.oldPath && file.oldPath.toLowerCase().includes(needle)) return true;
  if (file.projectName.toLowerCase().includes(needle)) return true;
  return false;
}

export function diffSideLabel(file: Pick<DiffFile, "staged" | "status">): string {
  if (file.status === "untracked") return "Untracked";
  return file.staged ? "HEAD → Index (staged)" : "Index → Working tree";
}

export function diffStatusTone(
  status: DiffFile["status"],
): "online" | "warning" | "danger" | "accent" | "neutral" {
  switch (status) {
    case "added":
      return "online";
    case "modified":
      return "warning";
    case "deleted":
      return "danger";
    case "renamed":
      return "accent";
    case "untracked":
      return "neutral";
  }
}

export function diffLineClass(line: string): string {
  if (line.startsWith("+") && !line.startsWith("+++")) {
    return "bg-diff-add-bg text-diff-add-text";
  }
  if (line.startsWith("-") && !line.startsWith("---")) {
    return "bg-diff-del-bg text-diff-del-text";
  }
  if (line.startsWith("@@")) {
    return "bg-diff-hunk-bg text-diff-hunk-text";
  }
  return "text-text-secondary";
}

export type UnifiedDiffLineKind =
  | "meta"
  | "hunk"
  | "add"
  | "del"
  | "context"
  | "no_newline";

export interface UnifiedDiffLine {
  readonly index: number;
  readonly kind: UnifiedDiffLineKind;
  readonly oldLine: number | null;
  readonly newLine: number | null;
  readonly text: string;
  readonly content: string;
}

const HUNK_HEADER_RE = /^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@/;

/**
 * Parses unified diff text into typed lines with left (old) and right (new)
 * line numbers. Distinguishes `+++` / `---` content lines inside a hunk body
 * from file-header metadata outside hunks, and preserves `\ No newline` markers.
 */
export function parseUnifiedDiffPatch(patch: string): UnifiedDiffLine[] {
  if (!patch) return [];
  const rawLines = patch.split("\n");
  const result: UnifiedDiffLine[] = [];

  let inHunk = false;
  let oldCursor = 0;
  let newCursor = 0;
  let oldRemaining = 0;
  let newRemaining = 0;

  for (let i = 0; i < rawLines.length; i++) {
    const line = rawLines[i]!;
    const hunkMatch = HUNK_HEADER_RE.exec(line);
    if (hunkMatch) {
      inHunk = true;
      oldCursor = Number.parseInt(hunkMatch[1]!, 10);
      oldRemaining = hunkMatch[2] !== undefined ? Number.parseInt(hunkMatch[2], 10) : 1;
      newCursor = Number.parseInt(hunkMatch[3]!, 10);
      newRemaining = hunkMatch[4] !== undefined ? Number.parseInt(hunkMatch[4], 10) : 1;
      result.push({
        index: i,
        kind: "hunk",
        oldLine: null,
        newLine: null,
        text: line,
        content: line,
      });
      continue;
    }

    if (inHunk) {
      if (line.startsWith("\\ ")) {
        result.push({
          index: i,
          kind: "no_newline",
          oldLine: null,
          newLine: null,
          text: line,
          content: line,
        });
        continue;
      }

      if (oldRemaining > 0 || newRemaining > 0) {
        if (line.startsWith("+")) {
          const currentNew = newCursor;
          newCursor += 1;
          newRemaining = Math.max(0, newRemaining - 1);
          result.push({
            index: i,
            kind: "add",
            oldLine: null,
            newLine: currentNew,
            text: line,
            content: line.slice(1),
          });
          continue;
        }
        if (line.startsWith("-")) {
          const currentOld = oldCursor;
          oldCursor += 1;
          oldRemaining = Math.max(0, oldRemaining - 1);
          result.push({
            index: i,
            kind: "del",
            oldLine: currentOld,
            newLine: null,
            text: line,
            content: line.slice(1),
          });
          continue;
        }
        if (line.startsWith(" ") || line === "") {
          // Trailing empty string after final newline in a patch ends cleanly.
          if (line === "" && i === rawLines.length - 1) {
            continue;
          }
          const currentOld = oldCursor;
          const currentNew = newCursor;
          oldCursor += 1;
          newCursor += 1;
          oldRemaining = Math.max(0, oldRemaining - 1);
          newRemaining = Math.max(0, newRemaining - 1);
          result.push({
            index: i,
            kind: "context",
            oldLine: currentOld,
            newLine: currentNew,
            text: line,
            content: line.startsWith(" ") ? line.slice(1) : line,
          });
          continue;
        }
      }

      // Leaving hunk body (e.g., next file header or truncated tail notice).
      inHunk = false;
    }

    if (line === "" && i === rawLines.length - 1) {
      continue;
    }

    result.push({
      index: i,
      kind: "meta",
      oldLine: null,
      newLine: null,
      text: line,
      content: line,
    });
  }

  return result;
}

export function unifiedDiffLineClass(kind: UnifiedDiffLineKind): string {
  switch (kind) {
    case "add":
      return "bg-diff-add-bg text-diff-add-text";
    case "del":
      return "bg-diff-del-bg text-diff-del-text";
    case "hunk":
      return "bg-diff-hunk-bg text-diff-hunk-text";
    case "no_newline":
      return "text-text-faint italic";
    case "meta":
      return "text-text-muted";
    case "context":
      return "text-text-secondary";
  }
}

export interface FileLineTarget {
  /** 1-based requested line number. */
  readonly line: number;
  /** Optional expected text at the requested line for drift/shift verification. */
  readonly expectedText?: string;
  /** Optional immediately preceding line text for disambiguating shifted matches. */
  readonly contextBefore?: string;
  /** Optional immediately following line text for disambiguating shifted matches. */
  readonly contextAfter?: string;
  /** Optional source side notice (e.g. when opening from a staged patch or historical Git ref). */
  readonly sourceSide?: "working_tree" | "staged_index" | "git_ref";
}

export type LineResolution =
  | {
      readonly status: "exact";
      readonly line: number;
      readonly warning: string | null;
    }
  | {
      readonly status: "shifted";
      readonly requestedLine: number;
      readonly resolvedLine: number;
      readonly warning: string;
    }
  | {
      readonly status: "missing";
      readonly requestedLine: number;
      readonly warning: string;
    }
  | {
      readonly status: "truncated";
      readonly requestedLine: number;
      readonly availableLines: number;
      readonly warning: string;
    };

/**
 * Verifies a requested 1-based line against actual loaded file lines.
 * When expected snippet context is supplied and the file changed on disk,
 * detects line shifts and only reports a shifted line when confirmed
 * unambiguously by content/context; never silently lands on an unverified line.
 */
export function resolveTargetLine(
  lines: readonly string[],
  target: FileLineTarget,
  truncated: boolean,
): LineResolution {
  const requested = Math.floor(target.line);
  const stagedCaveat =
    target.sourceSide === "staged_index"
      ? "Показана текущая версия на диске (индекс Git может отличаться)."
      : null;

  if (!Number.isFinite(requested) || requested < 1) {
    return {
      status: "missing",
      requestedLine: target.line,
      warning: "Некорректный номер строки.",
    };
  }

  const inRange = requested <= lines.length;
  if (!inRange && truncated && target.expectedText === undefined) {
    return {
      status: "truncated",
      requestedLine: requested,
      availableLines: lines.length,
      warning: `Файл обрезан до доступного лимита (${lines.length} строк); строка ${requested} находится за пределами загруженной части.`,
    };
  }

  const hasContext =
    target.expectedText !== undefined ||
    target.contextBefore !== undefined ||
    target.contextAfter !== undefined;

  if (!hasContext) {
    if (inRange) {
      return { status: "exact", line: requested, warning: stagedCaveat };
    }
    return {
      status: "missing",
      requestedLine: requested,
      warning: `Строка ${requested} отсутствует в текущей версии файла (всего строк: ${lines.length}). Выберите нужную строку вручную.`,
    };
  }

  const expectedText = target.expectedText;
  const matchesContextAt = (idx: number): { textOk: boolean; contextScore: number } => {
    const textOk = expectedText === undefined || lines[idx] === expectedText;
    let contextScore = 0;
    if (target.contextBefore !== undefined && idx > 0 && lines[idx - 1] === target.contextBefore) {
      contextScore += 1;
    }
    if (
      target.contextAfter !== undefined &&
      idx + 1 < lines.length &&
      lines[idx + 1] === target.contextAfter
    ) {
      contextScore += 1;
    }
    return { textOk, contextScore };
  };

  if (inRange) {
    const atRequested = matchesContextAt(requested - 1);
    const requiredContext =
      (target.contextBefore !== undefined ? 1 : 0) +
      (target.contextAfter !== undefined ? 1 : 0);
    if (
      atRequested.textOk &&
      (requiredContext === 0 || atRequested.contextScore > 0)
    ) {
      return { status: "exact", line: requested, warning: stagedCaveat };
    }
  }

  // Search for a confirmed shifted match when expectedText is known.
  if (expectedText !== undefined) {
    const candidates: Array<{ line: number; score: number; distance: number }> = [];
    for (let i = 0; i < lines.length; i++) {
      if (lines[i] !== expectedText) continue;
      const { contextScore } = matchesContextAt(i);
      candidates.push({
        line: i + 1,
        score: contextScore,
        distance: Math.abs(i + 1 - requested),
      });
    }

    if (candidates.length === 1) {
      const only = candidates[0]!;
      return {
        status: "shifted",
        requestedLine: requested,
        resolvedLine: only.line,
        warning: `Строка ${requested} изменилась или сместилась; показан подтверждённый фрагмент на строке ${only.line}.${stagedCaveat ? ` ${stagedCaveat}` : ""}`,
      };
    }

    if (candidates.length > 1) {
      const maxScore = Math.max(...candidates.map((c) => c.score));
      const best = candidates.filter((c) => c.score === maxScore);
      // Only confirm when context uniquely disambiguates the shifted line.
      if (maxScore > 0 && best.length === 1) {
        const confirmed = best[0]!;
        return {
          status: "shifted",
          requestedLine: requested,
          resolvedLine: confirmed.line,
          warning: `Строка ${requested} сместилась; по окружению подтверждена строка ${confirmed.line}.${stagedCaveat ? ` ${stagedCaveat}` : ""}`,
        };
      }
      return {
        status: "missing",
        requestedLine: requested,
        warning: `Строка ${requested} изменилась, а фрагмент встречается в файле несколько раз (${candidates.length}) без однозначного контекста. Выберите строку вручную.`,
      };
    }
  }

  if (!inRange && truncated) {
    return {
      status: "truncated",
      requestedLine: requested,
      availableLines: lines.length,
      warning: `Строка ${requested} не найдена в загруженной части: файл обрезан до ${lines.length} строк.`,
    };
  }

  return {
    status: "missing",
    requestedLine: requested,
    warning: !inRange
      ? `Строка ${requested} отсутствует в текущей версии файла (всего строк: ${lines.length}). Выберите нужную строку вручную.`
      : `Строка ${requested} изменилась и исходный фрагмент не подтверждён в текущей версии файла. Выберите нужную строку вручную.`,
  };
}

export interface DiffHunkSection {
  readonly hunkIndex: number;
  readonly headerLine: UnifiedDiffLine;
  readonly oldStart: number;
  readonly oldCount: number;
  readonly newStart: number;
  readonly newCount: number;
  readonly oldEnd: number;
  readonly newEnd: number;
  readonly lines: readonly UnifiedDiffLine[];
}

export interface ParsedDiffSections {
  readonly leadingMeta: readonly UnifiedDiffLine[];
  readonly hunks: readonly DiffHunkSection[];
}

/**
 * Groups parsed unified diff lines into leading file metadata and structured
 * hunk sections with inclusive start/end line bounds on both old and new sides.
 */
export function parseDiffHunkSections(
  parsedLines: readonly UnifiedDiffLine[],
): ParsedDiffSections {
  const leadingMeta: UnifiedDiffLine[] = [];
  const hunks: DiffHunkSection[] = [];
  let current: {
    headerLine: UnifiedDiffLine;
    oldStart: number;
    oldCount: number;
    newStart: number;
    newCount: number;
    lines: UnifiedDiffLine[];
  } | null = null;

  const flush = () => {
    if (!current) return;
    const oldEnd =
      current.oldCount > 0 ? current.oldStart + current.oldCount - 1 : current.oldStart;
    const newEnd =
      current.newCount > 0 ? current.newStart + current.newCount - 1 : current.newStart;
    hunks.push({
      hunkIndex: hunks.length,
      headerLine: current.headerLine,
      oldStart: current.oldStart,
      oldCount: current.oldCount,
      newStart: current.newStart,
      newCount: current.newCount,
      oldEnd,
      newEnd,
      lines: current.lines,
    });
    current = null;
  };

  for (const line of parsedLines) {
    if (line.kind === "hunk") {
      flush();
      const match = HUNK_HEADER_RE.exec(line.text.trim());
      const oldStart = match ? Number.parseInt(match[1]!, 10) : 0;
      const oldCount = match
        ? match[2] !== undefined
          ? Number.parseInt(match[2], 10)
          : 1
        : 0;
      const newStart = match ? Number.parseInt(match[3]!, 10) : 0;
      const newCount = match
        ? match[4] !== undefined
          ? Number.parseInt(match[4], 10)
          : 1
        : 0;
      current = {
        headerLine: line,
        oldStart,
        oldCount,
        newStart,
        newCount,
        lines: [],
      };
      continue;
    }
    if (!current) {
      leadingMeta.push(line);
    } else {
      current.lines.push(line);
    }
  }
  flush();
  return { leadingMeta, hunks };
}
