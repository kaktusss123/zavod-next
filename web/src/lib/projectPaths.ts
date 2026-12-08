/**
 * Pure Unix project path validation and parent-coverage helpers.
 * Never mutates path bytes, never collapses ".." or symlinks, and never
 * accepts Windows drive/UNC syntax (server targets Darwin and Linux only).
 */

export interface ValidatedProjectPath {
  readonly ok: true;
  readonly path: string;
}

export interface InvalidProjectPath {
  readonly ok: false;
  readonly reason: string;
}

export type ProjectPathValidationResult =
  | ValidatedProjectPath
  | InvalidProjectPath;

export interface CoveredProjectPath {
  readonly path: string;
  readonly coveredBy: string;
}

export interface ReducedProjectPaths {
  readonly effective: string[];
  readonly covered: CoveredProjectPath[];
}

function hasControlChar(value: string): boolean {
  for (let i = 0; i < value.length; i += 1) {
    const code = value.charCodeAt(i);
    if (code <= 0x1f || code === 0x7f) return true;
  }
  return false;
}

/**
 * Counts trailing ASCII/Unicode whitespace characters in a path so UI can
 * visually distinguish `/a` from `/a ` without altering the path itself.
 */
export function countTrailingWhitespace(path: string): number {
  let count = 0;
  for (let i = path.length - 1; i >= 0; i -= 1) {
    if (!/\s/.test(path[i])) break;
    count += 1;
  }
  return count;
}

/**
 * Validates a manually entered absolute Unix directory path without mutating
 * any bytes, trimming trailing spaces, or collapsing ambiguous slashes or "..".
 */
export function validateManualProjectPath(
  raw: string,
): ProjectPathValidationResult {
  if (raw.length === 0 || raw.trim().length === 0) {
    return { ok: false, reason: "Введите абсолютный Unix-путь к каталогу." };
  }
  if (hasControlChar(raw)) {
    return { ok: false, reason: "Путь содержит недопустимые управляющие символы." };
  }
  if (!raw.startsWith("/")) {
    if (raw.trimStart().startsWith("/")) {
      return { ok: false, reason: "Путь не должен начинаться с пробелов." };
    }
    return {
      ok: false,
      reason: "Укажите абсолютный Unix-путь, начинающийся с «/» (например, /work/app).",
    };
  }
  if (raw.includes("\\")) {
    return {
      ok: false,
      reason: "Обратная косая черта «\\» в пути не поддерживается.",
    };
  }
  if (raw.includes("//")) {
    return {
      ok: false,
      reason: "Путь не должен содержать повторяющиеся «/».",
    };
  }
  if (raw.length > 1 && raw.endsWith("/")) {
    return {
      ok: false,
      reason: "Уберите завершающий «/» из пути.",
    };
  }

  const segments = raw === "/" ? [] : raw.slice(1).split("/");
  if (segments.some((seg) => seg === "." || seg === "..")) {
    return {
      ok: false,
      reason: "Путь не должен содержать сегменты «.» или «..».",
    };
  }

  return { ok: true, path: raw };
}

/**
 * Returns true strictly when `parent` and `child` are valid absolute Unix paths
 * and `child` lies at or inside `parent` on a path-component boundary.
 * Never treats `/ab` or `/a ` as a descendant of `/a` and stays case-sensitive.
 */
export function isPathCoveredBy(child: string, parent: string): boolean {
  const childRes = validateManualProjectPath(child);
  const parentRes = validateManualProjectPath(parent);
  if (!childRes.ok || !parentRes.ok) return false;

  if (childRes.path === parentRes.path) return true;
  if (parentRes.path === "/") return true;
  return childRes.path.startsWith(`${parentRes.path}/`);
}

/**
 * Deduplicates project paths verbatim (preserving exact bytes and case) and
 * collapses children covered by an already selected parent path.
 */
export function reduceCoveredProjectPaths(
  paths: readonly string[],
): ReducedProjectPaths {
  const unique: string[] = [];
  const seen = new Set<string>();
  for (const raw of paths) {
    if (!raw || seen.has(raw)) continue;
    seen.add(raw);
    unique.push(raw);
  }

  const effective: string[] = [];
  const covered: CoveredProjectPath[] = [];

  for (const candidate of unique) {
    const coveringParent = unique.find(
      (other) => other !== candidate && isPathCoveredBy(candidate, other),
    );
    if (coveringParent) {
      covered.push({ path: candidate, coveredBy: coveringParent });
    } else {
      effective.push(candidate);
    }
  }

  return { effective, covered };
}

/**
 * Matches a project path against a user search query by basename or full path.
 */
export function matchesProjectQuery(path: string, query: string): boolean {
  const needle = query.trim().toLowerCase();
  if (!needle) return true;
  return path.toLowerCase().includes(needle);
}
