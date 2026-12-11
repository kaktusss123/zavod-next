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

/**
 * Formats an absolute Unix path using `~` when it lies inside `homeDir`.
 */
export function formatCompactProjectPath(
  path: string,
  homeDir?: string | null,
): string {
  if (!homeDir) return path;
  const cleanHome =
    homeDir.length > 1 && homeDir.endsWith("/") ? homeDir.slice(0, -1) : homeDir;
  if (path === cleanHome) return "~";
  if (path.startsWith(`${cleanHome}/`)) {
    return `~${path.slice(cleanHome.length)}`;
  }
  return path;
}

/**
 * Matches a project path against a search query checking both raw path and `~/`-abbreviated path.
 */
export function matchesProjectSearch(
  path: string,
  query: string,
  homeDir?: string | null,
): boolean {
  const needle = query.trim().toLowerCase();
  if (!needle) return true;
  if (path.toLowerCase().includes(needle)) return true;
  const compact = formatCompactProjectPath(path, homeDir);
  return compact !== path && compact.toLowerCase().includes(needle);
}

/**
 * Returns true when the unified picker input is in path navigation / manual path mode.
 */
export function isPathInputQuery(query: string): boolean {
  return (
    query.startsWith("/") ||
    query.startsWith("~") ||
    query.includes("\\") ||
    /^[a-zA-Z]:\//.test(query)
  );
}

export interface ParsedPathQuery {
  readonly dirPath: string | null;
  readonly leafFilter: string;
  readonly includeHidden: boolean;
}

function isBrowseableDirPath(dirPart: string): boolean {
  if (dirPart === "~" || dirPart === "/") return true;
  if (!dirPart.startsWith("/") && !dirPart.startsWith("~/")) return false;
  if (dirPart.includes("\\") || dirPart.includes("//")) return false;
  for (let i = 0; i < dirPart.length; i += 1) {
    const code = dirPart.charCodeAt(i);
    if (code <= 0x1f || code === 0x7f) return false;
  }
  const rest = dirPart.startsWith("~/") ? dirPart.slice(2) : dirPart.slice(1);
  for (const seg of rest.split("/")) {
    if (seg === "." || seg === "..") return false;
  }
  return true;
}

/**
 * Splits a `/` or `~`-prefixed input into the directory to list on the node and the
 * trailing leaf prefix to filter client-side. Trailing `/` lists that directory itself.
 * Returns `dirPath: null` when the directory prefix is syntactically invalid for POSIX browsing.
 */
export function parsePathQuery(query: string): ParsedPathQuery {
  if (query.includes("\\") || /^[a-zA-Z]:\//.test(query)) {
    return { dirPath: null, leafFilter: "", includeHidden: false };
  }
  if (query === "~" || query === "~/") {
    return { dirPath: "~", leafFilter: "", includeHidden: false };
  }
  if (query === "/") {
    return { dirPath: "/", leafFilter: "", includeHidden: false };
  }
  const lastSlash = query.lastIndexOf("/");
  if (lastSlash < 0) {
    if (query.startsWith("~")) {
      const leaf = query.slice(1);
      return { dirPath: "~", leafFilter: leaf, includeHidden: leaf.startsWith(".") };
    }
    return { dirPath: null, leafFilter: "", includeHidden: false };
  }
  const dirPart = lastSlash === 0 ? "/" : query.slice(0, lastSlash);
  const leafFilter = query.slice(lastSlash + 1);
  if (!isBrowseableDirPath(dirPart)) {
    return { dirPath: null, leafFilter, includeHidden: false };
  }
  return {
    dirPath: dirPart,
    leafFilter,
    includeHidden: leafFilter.startsWith("."),
  };
}

/**
 * Normalizes a manually entered path (expanding `~` when `homeDir` is known and
 * stripping trailing `/` on non-root paths) before applying strict POSIX validation.
 */
export function normalizePathForManualAdd(
  raw: string,
  homeDir?: string | null,
): ProjectPathValidationResult {
  if (raw.length === 0 || raw.trim().length === 0) {
    return validateManualProjectPath(raw);
  }
  let candidate = raw;
  if (candidate === "~" || candidate.startsWith("~/")) {
    if (!homeDir) {
      return {
        ok: false,
        reason: "Домашний каталог машины неизвестен — укажите полный путь, начинающийся с «/».",
      };
    }
    const cleanHome =
      homeDir.length > 1 && homeDir.endsWith("/") ? homeDir.slice(0, -1) : homeDir;
    candidate = candidate === "~" ? cleanHome : `${cleanHome}${candidate.slice(1)}`;
  }
  while (candidate.length > 1 && candidate.endsWith("/")) {
    candidate = candidate.slice(0, -1);
  }
  return validateManualProjectPath(candidate);
}

export interface DirectoryBreadcrumb {
  readonly label: string;
  readonly path: string;
}

/**
 * Builds clickable breadcrumbs for an absolute canonical directory path,
 * collapsing the `homeDir` prefix into a leading `~` segment when applicable.
 */
export function buildDirectoryBreadcrumbs(
  currentPath: string,
  homeDir?: string | null,
): DirectoryBreadcrumb[] {
  if (!currentPath) return [];
  const cleanHome =
    homeDir && homeDir.length > 1 && homeDir.endsWith("/")
      ? homeDir.slice(0, -1)
      : (homeDir ?? "");

  if (cleanHome && (currentPath === cleanHome || currentPath.startsWith(`${cleanHome}/`))) {
    const crumbs: DirectoryBreadcrumb[] = [{ label: "~", path: cleanHome }];
    const tail = currentPath.slice(cleanHome.length).replace(/^\/+/, "");
    if (!tail) return crumbs;
    let acc = cleanHome;
    for (const seg of tail.split("/")) {
      if (!seg) continue;
      acc = `${acc}/${seg}`;
      crumbs.push({ label: seg, path: acc });
    }
    return crumbs;
  }

  const crumbs: DirectoryBreadcrumb[] = [{ label: "/", path: "/" }];
  if (currentPath === "/") return crumbs;
  let acc = "";
  for (const seg of currentPath.slice(1).split("/")) {
    if (!seg) continue;
    acc = `${acc}/${seg}`;
    crumbs.push({ label: seg, path: acc });
  }
  return crumbs;
}

/**
 * Formats a compact chip label for a project path, prepending its immediate parent
 * directory name whenever another visible chip shares the same basename.
 */
export function formatProjectChipLabel(
  path: string,
  allVisiblePaths: readonly string[],
): string {
  const formatSegment = (seg: string) =>
    seg.replace(/\s+$/, (spaces) => "␣".repeat(spaces.length));
  if (path === "/") return "/";
  const idx = path.lastIndexOf("/");
  const base = idx >= 0 ? path.slice(idx + 1) || path : path;
  const normalizedBase = base.trim().toLowerCase();

  let dupCount = 0;
  for (const candidate of allVisiblePaths) {
    const cIdx = candidate.lastIndexOf("/");
    const cBase = candidate === "/" ? "/" : cIdx >= 0 ? candidate.slice(cIdx + 1) || candidate : candidate;
    if (cBase.trim().toLowerCase() === normalizedBase) {
      dupCount += 1;
      if (dupCount > 1) break;
    }
  }
  if (dupCount <= 1 || idx <= 0) {
    return formatSegment(base);
  }
  const parentPath = path.slice(0, idx);
  const parentSlash = parentPath.lastIndexOf("/");
  const parentName = parentSlash >= 0 ? parentPath.slice(parentSlash + 1) : parentPath;
  if (!parentName) {
    return formatSegment(base);
  }
  return `${formatSegment(parentName)}/${formatSegment(base)}`;
}
