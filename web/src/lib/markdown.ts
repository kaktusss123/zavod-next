import DOMPurify, {
  type Config as DOMPurifyConfig,
  type DOMPurify as DOMPurifyInstance,
} from "dompurify";
import { Marked, type Token, type Tokens } from "marked";
import type { ProjectRef } from "../gen/client.js";

export type ParsedMarkdownHref =
  | { readonly kind: "external"; readonly href: string }
  | { readonly kind: "mailto"; readonly href: string }
  | { readonly kind: "anchor"; readonly hash: string }
  | {
      readonly kind: "file";
      readonly rawHref: string;
      readonly path: string;
      readonly line: number | null;
      readonly column: number | null;
      readonly isAbsolute: boolean;
    }
  | { readonly kind: "unsafe" };

export interface FileLinkCandidate {
  readonly rootKind: "project" | "session" | "host";
  readonly projectName: string | null;
  readonly bindingId: string | null;
  readonly canonicalPath: string;
  readonly addedAt: string | null;
  readonly fullPath: string;
  readonly relativePath: string;
  readonly line: number | null;
}

export type FileLinkResolution =
  | { readonly status: "resolved"; readonly candidate: FileLinkCandidate }
  | { readonly status: "ambiguous"; readonly candidates: readonly FileLinkCandidate[] }
  | { readonly status: "unavailable"; readonly reason: string };

const DOUBLE_ENCODED_TRAVERSAL_RE = /%25(?:2e|2f|5c|00)/i;
const HASH_LINE_RE = /^#L(\d+)(?:C(\d+))?(?:-L?\d+(?:C\d+)?)?$/i;
const TRAILING_LINE_COL_RE = /:(\d+)(?::(\d+))?$/;
const FILE_WITH_LINE_ONLY_RE = /^[^/:\\]+\.[^/:\\]+:\d+(?::\d+)?$/;
const SCHEME_PREFIX_RE = /^[a-zA-Z][a-zA-Z0-9+.-]*:/;

function hasControlChars(value: string): boolean {
  for (let i = 0; i < value.length; i++) {
    const code = value.charCodeAt(i);
    if (code <= 0x1f || code === 0x7f) return true;
  }
  return false;
}

function normalizeHref(href: string): string {
  let start = 0;
  let end = href.length;
  while (start < end && href.charCodeAt(start) <= 0x20) start += 1;
  while (end > start && href.charCodeAt(end - 1) <= 0x20) end -= 1;
  return href.slice(start, end).replace(/[\t\n\r]/g, "");
}

function parsePositiveInt(raw: string | undefined): number | null {
  if (!raw) return null;
  const parsed = Number.parseInt(raw, 10);
  return Number.isSafeInteger(parsed) && parsed >= 1 ? parsed : null;
}

function decodeOnceStrict(raw: string): string | null {
  if (DOUBLE_ENCODED_TRAVERSAL_RE.test(raw)) return null;
  try {
    const decoded = decodeURIComponent(raw);
    if (hasControlChars(decoded)) return null;
    // Reject inputs that still contain encoded dots/slashes/nulls after one decode.
    if (/%(?:2e|2f|5c|00)/i.test(decoded)) return null;
    return decoded;
  } catch {
    return null;
  }
}

function hasUnsafePathSegments(decodedPath: string): boolean {
  if (!decodedPath || decodedPath.includes("\\")) return true;
  if (decodedPath.startsWith("//")) return true;
  const segments = decodedPath.split("/");
  for (const seg of segments) {
    if (seg === "..") return true;
  }
  return false;
}

function normalizePosixPath(path: string, isAbsolute: boolean): string {
  const parts = path.split("/").filter((seg) => seg.length > 0 && seg !== ".");
  return isAbsolute ? `/${parts.join("/")}` : parts.join("/");
}

/**
 * Classifies a Markdown link href into an external URL, mailto, in-page anchor,
 * safe workspace file link (with optional positive line/column), or unsafe href.
 * Rejects dangerous schemes, protocol-relative/UNC paths, double encoding, and
 * `..` path traversal while preserving spaces, Unicode, and colons in filenames.
 */
export function classifyMarkdownHref(href: string): ParsedMarkdownHref {
  const normalized = normalizeHref(href);
  if (!normalized || hasControlChars(normalized)) {
    return { kind: "unsafe" };
  }
  if (normalized.startsWith("#")) {
    return { kind: "anchor", hash: normalized };
  }
  // Reject protocol-relative and UNC/network paths (//host, /\host, \/host, \\host).
  if (/^[/\\]{2}/.test(normalized) || normalized.includes("\\")) {
    return { kind: "unsafe" };
  }

  if (SCHEME_PREFIX_RE.test(normalized)) {
    try {
      const parsed = new URL(normalized);
      if (parsed.protocol === "http:" || parsed.protocol === "https:") {
        return { kind: "external", href: normalized };
      }
      if (parsed.protocol === "mailto:") {
        return { kind: "mailto", href: normalized };
      }
    } catch {
      // Fall through to check whether this is a single-segment filename with `:line`.
    }
    if (!FILE_WITH_LINE_ONLY_RE.test(normalized)) {
      return { kind: "unsafe" };
    }
  }

  // Split optional `#fragment` before decoding so `%23` stays inside the filename.
  const hashIdx = normalized.indexOf("#");
  const rawWithoutHash = hashIdx >= 0 ? normalized.slice(0, hashIdx) : normalized;
  const rawHash = hashIdx >= 0 ? normalized.slice(hashIdx) : "";

  // Drop query strings from file paths if present, rejecting unsafe encoded chars.
  const queryIdx = rawWithoutHash.indexOf("?");
  const rawPathPart = queryIdx >= 0 ? rawWithoutHash.slice(0, queryIdx) : rawWithoutHash;
  if (!rawPathPart) {
    return { kind: "unsafe" };
  }

  const decoded = decodeOnceStrict(rawPathPart);
  if (decoded === null || hasUnsafePathSegments(decoded)) {
    return { kind: "unsafe" };
  }

  let filePath = decoded;
  let line: number | null = null;
  let column: number | null = null;

  if (rawHash) {
    const hashLine = HASH_LINE_RE.exec(rawHash);
    if (hashLine) {
      line = parsePositiveInt(hashLine[1]);
      column = parsePositiveInt(hashLine[2]);
    }
  }

  if (line === null) {
    const lineColMatch = TRAILING_LINE_COL_RE.exec(filePath);
    if (lineColMatch) {
      const candidateLine = parsePositiveInt(lineColMatch[1]);
      const candidateCol = parsePositiveInt(lineColMatch[2]);
      const basePath = filePath.slice(0, lineColMatch.index);
      if (candidateLine !== null && basePath.length > 0 && !basePath.endsWith("/")) {
        filePath = basePath;
        line = candidateLine;
        column = candidateCol;
      }
    }
  }

  const isAbsolute = filePath.startsWith("/");
  const cleanPath = normalizePosixPath(filePath, isAbsolute);
  if (!cleanPath || cleanPath === "/") {
    return { kind: "unsafe" };
  }

  return {
    kind: "file",
    rawHref: normalized,
    path: cleanPath,
    line,
    column,
    isAbsolute,
  };
}

function stripTrailingSlash(path: string): string {
  return path.length > 1 ? path.replace(/\/+$/, "") : path;
}

function pathWithinRoot(absPath: string, rootPath: string): string | null {
  const cleanRoot = stripTrailingSlash(rootPath);
  if (absPath === cleanRoot) return "";
  if (absPath.startsWith(`${cleanRoot}/`)) {
    return absPath.slice(cleanRoot.length + 1);
  }
  return null;
}

/**
 * Resolves a parsed Markdown file link against attached projects and the
 * session workspace directory, or opens any absolute local path directly on
 * the owning node (`rootKind: "host"`). Returns explicit candidates when a
 * relative path is ambiguous across multiple session roots.
 */
export function resolveMarkdownFileTarget(
  parsed: Extract<ParsedMarkdownHref, { kind: "file" }>,
  projects: readonly ProjectRef[],
  sessionWorkspaceDir: string | null | undefined,
): FileLinkResolution {
  const cleanSessionDir = sessionWorkspaceDir
    ? stripTrailingSlash(sessionWorkspaceDir)
    : null;

  if (parsed.isAbsolute) {
    // Match the narrowest (longest canonicalPath) session root when present.
    let best: FileLinkCandidate | null = null;
    for (const proj of projects) {
      const rel = pathWithinRoot(parsed.path, proj.canonicalPath);
      if (rel === null || rel === "") continue;
      const rootLen = stripTrailingSlash(proj.canonicalPath).length;
      if (!best || rootLen > stripTrailingSlash(best.canonicalPath).length) {
        best = {
          rootKind: "project",
          projectName: proj.name,
          bindingId: proj.bindingId ?? null,
          canonicalPath: stripTrailingSlash(proj.canonicalPath),
          addedAt: proj.addedAt ?? null,
          fullPath: `${stripTrailingSlash(proj.canonicalPath)}/${rel}`,
          relativePath: rel,
          line: parsed.line,
        };
      }
    }
    if (cleanSessionDir) {
      const rel = pathWithinRoot(parsed.path, cleanSessionDir);
      if (
        rel !== null &&
        rel !== "" &&
        (!best || cleanSessionDir.length > stripTrailingSlash(best.canonicalPath).length)
      ) {
        best = {
          rootKind: "session",
          projectName: null,
          bindingId: null,
          canonicalPath: cleanSessionDir,
          addedAt: null,
          fullPath: `${cleanSessionDir}/${rel}`,
          relativePath: rel,
          line: parsed.line,
        };
      }
    }
    if (best) {
      return { status: "resolved", candidate: best };
    }
    return {
      status: "resolved",
      candidate: {
        rootKind: "host",
        projectName: null,
        bindingId: null,
        canonicalPath: "/",
        addedAt: null,
        fullPath: parsed.path,
        relativePath: parsed.path,
        line: parsed.line,
      },
    };
  }

  // Relative path: check explicit `<projectName>/<subpath>` prefix first.
  const firstSlash = parsed.path.indexOf("/");
  if (firstSlash > 0) {
    const prefix = parsed.path.slice(0, firstSlash);
    const rest = parsed.path.slice(firstSlash + 1);
    if (rest) {
      const matchingProjects = projects.filter((p) => p.name === prefix);
      if (matchingProjects.length === 1) {
        const proj = matchingProjects[0]!;
        const root = stripTrailingSlash(proj.canonicalPath);
        return {
          status: "resolved",
          candidate: {
            rootKind: "project",
            projectName: proj.name,
            bindingId: proj.bindingId ?? null,
            canonicalPath: root,
            addedAt: proj.addedAt ?? null,
            fullPath: `${root}/${rest}`,
            relativePath: rest,
            line: parsed.line,
          },
        };
      }
    }
  }

  const candidates: FileLinkCandidate[] = [];
  for (const proj of projects) {
    const root = stripTrailingSlash(proj.canonicalPath);
    candidates.push({
      rootKind: "project",
      projectName: proj.name,
      bindingId: proj.bindingId ?? null,
      canonicalPath: root,
      addedAt: proj.addedAt ?? null,
      fullPath: `${root}/${parsed.path}`,
      relativePath: parsed.path,
      line: parsed.line,
    });
  }
  if (cleanSessionDir) {
    candidates.push({
      rootKind: "session",
      projectName: null,
      bindingId: null,
      canonicalPath: cleanSessionDir,
      addedAt: null,
      fullPath: `${cleanSessionDir}/${parsed.path}`,
      relativePath: parsed.path,
      line: parsed.line,
    });
  }

  if (candidates.length === 0) {
    return {
      status: "unavailable",
      reason: "Нет подключённых корней для открытия файла.",
    };
  }
  if (candidates.length === 1) {
    return { status: "resolved", candidate: candidates[0]! };
  }
  if (projects.length === 1 && !parsed.path.startsWith("uploads/")) {
    return { status: "resolved", candidate: candidates[0]! };
  }
  return { status: "ambiguous", candidates };
}

function isSafeExternalUrl(href: string): boolean {
  return classifyMarkdownHref(href).kind === "external";
}

function isAllowedHref(href: string): boolean {
  return classifyMarkdownHref(href).kind !== "unsafe";
}

function escapeHtml(value: string): string {
  return value
    .replaceAll("&", "&amp;")
    .replaceAll('"', "&quot;")
    .replaceAll("'", "&#39;")
    .replaceAll("<", "&lt;")
    .replaceAll(">", "&gt;");
}

const CODE_TOKEN_RE =
  /(#[^\n]*|\/\/[^\n]*|"(?:\\.|[^"\\\n])*"|'(?:\\.|[^'\\\n])*'|`(?:\\.|[^`\\\n])*`|\b(?:if|then|else|fi|for|in|do|done|while|case|esac|function|return|export|local|const|let|var|async|await|import|from|type|interface|func|package|struct|class|def|try|catch|throw|new|true|false|null|undefined|nil|test|git|npm|go|rg|grep|sed|ls|cat|curl|docker|kubectl|echo|cd)\b|\b\d+(?:\.\d+)?\b|--?[a-zA-Z0-9_-]+)/g;

function highlightCodeHtml(source: string, lang: string): string {
  if (!lang || source.length > 24_000) {
    return escapeHtml(source);
  }
  const lower = lang.toLowerCase();
  const hashComments = new Set([
    "sh",
    "bash",
    "zsh",
    "shell",
    "py",
    "python",
    "yaml",
    "yml",
    "toml",
    "rb",
    "ruby",
    "makefile",
    "make",
  ]);
  const slashComments = new Set([
    "js",
    "ts",
    "jsx",
    "tsx",
    "mjs",
    "cjs",
    "go",
    "rust",
    "rs",
    "java",
    "c",
    "cpp",
    "cs",
    "css",
    "scss",
    "jsonc",
    "svelte",
  ]);
  const allowHash = hashComments.has(lower);
  const allowSlash = slashComments.has(lower);
  let out = "";
  let lastIndex = 0;
  CODE_TOKEN_RE.lastIndex = 0;
  for (const match of source.matchAll(CODE_TOKEN_RE)) {
    const idx = match.index ?? 0;
    const tok = match[0];
    if (idx > lastIndex) {
      out += escapeHtml(source.slice(lastIndex, idx));
    }
    let cls: string | null = null;
    if (tok.startsWith("#")) {
      cls = allowHash ? "tok-comment" : null;
    } else if (tok.startsWith("//")) {
      cls = allowSlash ? "tok-comment" : null;
    } else if (tok.startsWith('"') || tok.startsWith("'") || tok.startsWith("`")) {
      cls = "tok-string";
    } else if (tok.startsWith("-")) {
      cls = "tok-flag";
    } else if (/^\d/.test(tok)) {
      cls = "tok-number";
    } else {
      cls = "tok-keyword";
    }
    out += cls ? `<span class="${cls}">${escapeHtml(tok)}</span>` : escapeHtml(tok);
    lastIndex = idx + tok.length;
  }
  if (lastIndex < source.length) {
    out += escapeHtml(source.slice(lastIndex));
  }
  return out;
}

// Local agent URIs are never browser URLs. Send only the absolute path through
// the same validation and session-root resolution as plain workspace links.
function agentFilePath(href: string): string | undefined {
  return /^(?:sandbox:|file:\/\/)(\/(?!\/).*)$/i.exec(href)?.[1];
}

// Images inside links contribute their text label, never a nested anchor or auto-fetched <img>.
function linkLabelToken(token: Token): Token {
  if (token.type === "image") {
    const path = agentFilePath(token.href);
    return { type: "text", raw: token.raw, text: token.text || path || token.href };
  }
  if ("tokens" in token && token.tokens) {
    return { ...token, tokens: token.tokens.map(linkLabelToken) };
  }
  return token;
}

const markdownParser = new Marked({
  gfm: true,
  breaks: true,
  async: false,
  renderer: {
    code({ text, lang }: Tokens.Code): string {
      const safeLang = (lang ?? "").trim().split(/\s+/)[0] ?? "";
      const langClass = safeLang ? ` class="language-${escapeHtml(safeLang)}"` : "";
      const head = `<div class="zavod-code-head"><span class="zavod-code-lang">${escapeHtml(safeLang)}</span><button type="button" class="zavod-code-copy" data-zavod-code-copy="true">Copy</button></div>`;
      return `<div class="zavod-code-block">${head}<pre><code${langClass}>${highlightCodeHtml(text, safeLang)}</code></pre></div>`;
    },
    image(this, image: Tokens.Image) {
      const path = agentFilePath(image.href);
      if (path) {
        const text = image.text || path;
        return this.link({
          ...image,
          type: "link",
          tokens: [{ type: "text", raw: text, text }],
        });
      }
      // Never auto-fetch remote or arbitrary Markdown images on render (prevents zero-click
      // data exfiltration via prompt-injected image URLs). Render safe http(s) URLs as links.
      const classified = classifyMarkdownHref(image.href);
      if (classified.kind === "external") {
        const text = image.text || image.href;
        return this.link({
          ...image,
          type: "link",
          tokens: [{ type: "text", raw: text, text }],
        });
      }
      return escapeHtml(image.text || "");
    },
    link(this, { href: destination, title, tokens }: Tokens.Link): string {
      const href = agentFilePath(destination) ?? destination;
      const label = this.parser.parseInline(tokens.map(linkLabelToken));
      if (!href) return label;
      const classified = classifyMarkdownHref(href);
      if (classified.kind === "unsafe") {
        return label;
      }
      const titleAttr = title ? ` title="${escapeHtml(title)}"` : "";
      const externalAttrs =
        classified.kind === "external"
          ? ' target="_blank" rel="noopener noreferrer"'
          : "";
      const fileAttr =
        classified.kind === "file"
          ? ` data-zavod-file-href="${escapeHtml(classified.rawHref)}"`
          : "";
      return `<a href="${escapeHtml(href)}"${titleAttr}${externalAttrs}${fileAttr}>${label}</a>`;
    },
  },
});

let purifier: DOMPurifyInstance | null = null;

function getPurifier(): DOMPurifyInstance | null {
  if (typeof window === "undefined") return null;
  if (!purifier) {
    const instance = DOMPurify(window);
    if (!instance.isSupported) return null;
    instance.addHook("afterSanitizeAttributes", (node: Element) => {
      if (node.tagName === "A") {
        const href = node.getAttribute("href");
        if (!href || !isAllowedHref(href)) {
          node.removeAttribute("href");
          node.removeAttribute("target");
          node.removeAttribute("rel");
          node.removeAttribute("data-zavod-file-href");
        } else if (isSafeExternalUrl(href)) {
          node.setAttribute("target", "_blank");
          node.setAttribute("rel", "noopener noreferrer");
          node.removeAttribute("data-zavod-file-href");
        } else {
          node.removeAttribute("target");
          node.removeAttribute("rel");
          const classified = classifyMarkdownHref(href);
          if (classified.kind === "file") {
            node.setAttribute("data-zavod-file-href", classified.rawHref);
          } else {
            node.removeAttribute("data-zavod-file-href");
          }
        }
      }
    });
    purifier = instance;
  }
  return purifier;
}

const SANITIZE_CONFIG: DOMPurifyConfig = {
  USE_PROFILES: { html: true },
  ADD_ATTR: ["data-zavod-file-href", "data-zavod-code-copy"],
  FORBID_TAGS: [
    "style",
    "iframe",
    "object",
    "embed",
    "form",
    "script",
    "img",
    "picture",
    "source",
    "audio",
    "video",
    "track",
  ],
  FORBID_ATTR: ["style"],
};

export type MarkdownSource = string | Token[];

export interface Visualization {
  kind: "visualization";
  path: string;
  title: string;
  wide: boolean;
  deferred: boolean;
  // True once following tokens prove subsequent streamed text cannot alter this paragraph.
  closed: boolean;
}
type AnswerBlock = { kind: "markdown"; content: MarkdownSource } | Visualization;

const AUTO_VISUALIZATIONS = 8;
const VISUALIZATION_TITLE = /^[^\\[\]\p{Cc}\p{Zl}\p{Zp}]{1,120}$/u;

function visualization(text: string, deferred: boolean, closed: boolean): Visualization | undefined {
  const own = /^!\[(.+)\]\((zavod-viz:[a-f0-9]{64})(\?wide)?\)$/.exec(text);
  if (own && own[1].trim() && VISUALIZATION_TITLE.test(own[1])) {
    return { kind: "visualization", title: own[1], path: own[2], wide: !!own[3], deferred, closed };
  }
  const native = /^\ue200visualize\ue202(\{.*\})\ue201$/.exec(text);
  if (!native) return;
  try {
    const data = JSON.parse(native[1]);
    if (typeof data.path !== "string") return;
    // Only forward identifiers. The owning node determines the filesystem root.
    const match = /^\/(?:[^/]+\/)*\.codex\/visualizations\/([\w-]{1,128}\/[\w-]{1,128}\.html)$/.exec(data.path);
    if (!match) return;
    const title = data.title ?? "Визуализация";
    if (typeof title !== "string" || !title.trim() || !VISUALIZATION_TITLE.test(title)) return;
    return {
      kind: "visualization",
      title,
      path: "zavod-viz:codex/" + match[1],
      wide: data.mode === "wide",
      deferred,
      closed,
    };
  } catch {
    return;
  }
}

const BLANK_LINE = /\n[ \t]*\n/;

// Only whole top-level paragraphs can publish a frame. Lex once so code,
// quotes and reference definitions keep their meaning across frames.
export function answerBlocks(source: string): AnswerBlock[] {
  if (!source.includes("zavod-viz:") && !source.includes("\ue200visualize")) {
    return [{ kind: "markdown", content: source }];
  }
  const normalized = source.replace(/\r\n|\r/g, "\n");
  const blocks: AnswerBlock[] = [];
  const tokens = markdownParser.lexer(normalized);
  let start = 0;
  let count = 0;
  let offset = 0;
  function appendMarkdown(end: number) {
    const content = tokens.slice(start, end);
    if (content.some((token) => token.type !== "space" && token.type !== "def")) {
      blocks.push({ kind: "markdown", content });
    }
  }
  tokens.forEach((token, index) => {
    offset += token.raw.length;
    if (token.type !== "paragraph") return;
    const next = tokens[index + 1];
    // Require a real blank line in the normalized source after this paragraph:
    // nothing appended past a blank line can retroactively merge into or alter
    // the paragraph (including marked's setext-heading and list-whitespace quirks).
    const closed = next !== undefined && BLANK_LINE.test(normalized.slice(offset));
    const ref = visualization(token.raw.trim(), count >= AUTO_VISUALIZATIONS, closed);
    if (!ref) return;
    count++;
    appendMarkdown(index);
    blocks.push(ref);
    start = index + 1;
  });
  appendMarkdown(tokens.length);
  return blocks;
}

const MARKDOWN_HTML_CACHE_MAX = 256;
const markdownHtmlCache = new Map<string, string>();

/**
 * Renders GFM Markdown into sanitized HTML safe for injection into the DOM.
 * External http(s) links always open in a new tab with rel="noopener noreferrer".
 * Safe workspace file links are marked with `data-zavod-file-href`.
 */
export function renderMarkdown(source: MarkdownSource): string {
  if (!source) return "";
  const activePurifier = getPurifier();
  if (!activePurifier) {
    return escapeHtml(typeof source === "string" ? source : source.map((t) => t.raw).join(""));
  }
  if (typeof source === "string") {
    const cached = markdownHtmlCache.get(source);
    if (cached !== undefined) {
      markdownHtmlCache.delete(source);
      markdownHtmlCache.set(source, cached);
      return cached;
    }
    const rawHtml = markdownParser.parse(source, { async: false });
    const sanitized = activePurifier.sanitize(rawHtml, SANITIZE_CONFIG);
    markdownHtmlCache.set(source, sanitized);
    if (markdownHtmlCache.size > MARKDOWN_HTML_CACHE_MAX) {
      const oldest = markdownHtmlCache.keys().next().value;
      if (oldest !== undefined) markdownHtmlCache.delete(oldest);
    }
    return sanitized;
  }
  const rawHtml = markdownParser.parser(source);
  return activePurifier.sanitize(rawHtml, SANITIZE_CONFIG);
}
