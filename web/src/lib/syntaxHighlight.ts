export type SyntaxLanguage =
  | "ts"
  | "go"
  | "py"
  | "json"
  | "css"
  | "html"
  | "shell"
  | "yaml"
  | "rust"
  | "md"
  | "plain";

export type SyntaxTokenKind =
  | "plain"
  | "keyword"
  | "string"
  | "comment"
  | "number"
  | "type"
  | "property"
  | "tag";

export interface SyntaxToken {
  readonly text: string;
  readonly kind: SyntaxTokenKind;
}

export interface HighlightedSegment {
  readonly text: string;
  readonly kind: SyntaxTokenKind;
  readonly matchIdx: number | null;
}

export interface LineMatchRange {
  readonly start: number;
  readonly end: number;
  readonly matchIdx: number;
}

const TS_KEYWORDS = new Set([
  "as",
  "async",
  "await",
  "break",
  "case",
  "catch",
  "class",
  "const",
  "continue",
  "default",
  "delete",
  "do",
  "else",
  "enum",
  "export",
  "extends",
  "false",
  "finally",
  "for",
  "from",
  "function",
  "if",
  "implements",
  "import",
  "in",
  "instanceof",
  "interface",
  "let",
  "new",
  "null",
  "of",
  "private",
  "protected",
  "public",
  "readonly",
  "return",
  "static",
  "super",
  "switch",
  "this",
  "throw",
  "true",
  "try",
  "type",
  "typeof",
  "undefined",
  "var",
  "void",
  "while",
  "yield",
]);

const GO_KEYWORDS = new Set([
  "break",
  "case",
  "chan",
  "const",
  "continue",
  "default",
  "defer",
  "else",
  "fallthrough",
  "false",
  "for",
  "func",
  "go",
  "goto",
  "if",
  "import",
  "interface",
  "map",
  "nil",
  "package",
  "range",
  "return",
  "select",
  "struct",
  "switch",
  "true",
  "type",
  "var",
]);

const PY_KEYWORDS = new Set([
  "and",
  "as",
  "assert",
  "async",
  "await",
  "break",
  "class",
  "continue",
  "def",
  "del",
  "elif",
  "else",
  "except",
  "False",
  "finally",
  "for",
  "from",
  "global",
  "if",
  "import",
  "in",
  "is",
  "lambda",
  "None",
  "nonlocal",
  "not",
  "or",
  "pass",
  "raise",
  "return",
  "True",
  "try",
  "while",
  "with",
  "yield",
]);

const RUST_KEYWORDS = new Set([
  "as",
  "async",
  "await",
  "break",
  "const",
  "continue",
  "crate",
  "else",
  "enum",
  "extern",
  "false",
  "fn",
  "for",
  "if",
  "impl",
  "in",
  "let",
  "loop",
  "match",
  "mod",
  "move",
  "mut",
  "pub",
  "ref",
  "return",
  "self",
  "Self",
  "static",
  "struct",
  "super",
  "trait",
  "true",
  "type",
  "unsafe",
  "use",
  "where",
  "while",
]);

const SHELL_KEYWORDS = new Set([
  "case",
  "do",
  "done",
  "elif",
  "else",
  "esac",
  "export",
  "fi",
  "for",
  "function",
  "if",
  "in",
  "local",
  "return",
  "set",
  "then",
  "until",
  "while",
]);

const JSON_KEYWORDS = new Set(["true", "false", "null"]);

const KEYWORDS_BY_LANG: Readonly<Partial<Record<SyntaxLanguage, ReadonlySet<string>>>> = {
  ts: TS_KEYWORDS,
  go: GO_KEYWORDS,
  py: PY_KEYWORDS,
  rust: RUST_KEYWORDS,
  shell: SHELL_KEYWORDS,
  json: JSON_KEYWORDS,
  yaml: JSON_KEYWORDS,
};

export function detectSyntaxLanguage(filePath?: string | null): SyntaxLanguage {
  if (!filePath) return "plain";
  const lower = filePath.toLowerCase();
  const base = lower.slice(lower.lastIndexOf("/") + 1);
  if (base === "makefile" || base === "dockerfile") return "shell";
  const dot = base.lastIndexOf(".");
  if (dot < 0) return "plain";
  const ext = base.slice(dot + 1);
  switch (ext) {
    case "ts":
    case "tsx":
    case "mts":
    case "cts":
    case "js":
    case "jsx":
    case "mjs":
    case "cjs":
    case "svelte":
    case "vue":
      return "ts";
    case "go":
      return "go";
    case "py":
      return "py";
    case "json":
    case "jsonc":
      return "json";
    case "css":
    case "scss":
      return "css";
    case "html":
    case "htm":
    case "xml":
    case "svg":
      return "html";
    case "sh":
    case "bash":
    case "zsh":
      return "shell";
    case "yml":
    case "yaml":
    case "toml":
      return "yaml";
    case "rs":
      return "rust";
    case "md":
    case "mdx":
      return "md";
    default:
      return "plain";
  }
}

function isIdentStart(ch: string): boolean {
  const code = ch.charCodeAt(0);
  return (
    (code >= 65 && code <= 90) ||
    (code >= 97 && code <= 122) ||
    code === 95 ||
    code === 36
  );
}

function isIdentPart(ch: string): boolean {
  const code = ch.charCodeAt(0);
  return isIdentStart(ch) || (code >= 48 && code <= 57);
}

function isDigit(ch: string): boolean {
  const code = ch.charCodeAt(0);
  return code >= 48 && code <= 57;
}

function pushToken(out: SyntaxToken[], text: string, kind: SyntaxTokenKind): void {
  if (!text) return;
  const prev = out[out.length - 1];
  if (prev && prev.kind === kind) {
    out[out.length - 1] = { text: prev.text + text, kind };
    return;
  }
  out.push({ text, kind });
}

function scanQuoted(line: string, start: number, quote: string): number {
  let i = start + 1;
  while (i < line.length) {
    const ch = line[i]!;
    if (ch === "\\" && quote !== "`") {
      i += 2;
      continue;
    }
    if (ch === "\\" && quote === "`") {
      i += 2;
      continue;
    }
    if (ch === quote) return i + 1;
    i += 1;
  }
  return line.length;
}

/**
 * Lightweight, linear-time syntax tokenizer for single lines of code.
 * Returns structured tokens rendered as text nodes without raw HTML injection.
 */
export function tokenizeCodeLine(
  line: string,
  lang: SyntaxLanguage,
): readonly SyntaxToken[] {
  if (!line || lang === "plain") {
    return line ? [{ text: line, kind: "plain" }] : [];
  }

  if (lang === "md") {
    if (/^\s*#{1,6}\s/.test(line)) {
      return [{ text: line, kind: "keyword" }];
    }
    if (/^\s*```/.test(line)) {
      return [{ text: line, kind: "comment" }];
    }
    return [{ text: line, kind: "plain" }];
  }

  const out: SyntaxToken[] = [];
  const keywords = KEYWORDS_BY_LANG[lang];
  const hasSlashComment = lang === "ts" || lang === "go" || lang === "rust" || lang === "css" || lang === "json";
  const hasHashComment = lang === "py" || lang === "shell" || lang === "yaml";
  const hasTags = lang === "ts" || lang === "html";
  const n = line.length;
  let i = 0;

  while (i < n) {
    const ch = line[i]!;
    const next = i + 1 < n ? line[i + 1]! : "";

    // Line & inline block comments
    if (hasSlashComment && ch === "/" && next === "/") {
      pushToken(out, line.slice(i), "comment");
      break;
    }
    if (hasSlashComment && ch === "/" && next === "*") {
      const end = line.indexOf("*/", i + 2);
      const stop = end >= 0 ? end + 2 : n;
      pushToken(out, line.slice(i, stop), "comment");
      i = stop;
      continue;
    }
    if (hasHashComment && ch === "#") {
      pushToken(out, line.slice(i), "comment");
      break;
    }
    if (hasTags && ch === "<" && line.startsWith("<!--", i)) {
      const end = line.indexOf("-->", i + 4);
      const stop = end >= 0 ? end + 3 : n;
      pushToken(out, line.slice(i, stop), "comment");
      i = stop;
      continue;
    }

    // Strings
    if (ch === '"' || ch === "'" || (ch === "`" && (lang === "ts" || lang === "go" || lang === "shell"))) {
      const stop = scanQuoted(line, i, ch);
      const tokenText = line.slice(i, stop);
      // JSON property keys: `"key":`
      if (lang === "json" && ch === '"') {
        let j = stop;
        while (j < n && (line[j] === " " || line[j] === "\t")) j += 1;
        if (line[j] === ":") {
          pushToken(out, tokenText, "property");
          i = stop;
          continue;
        }
      }
      pushToken(out, tokenText, "string");
      i = stop;
      continue;
    }

    // HTML / Svelte / JSX tag names like `<div`, `</div`, `<Component`
    if (hasTags && ch === "<" && (next === "/" || isIdentStart(next))) {
      const start = i;
      let j = i + 1;
      if (line[j] === "/") j += 1;
      const nameStart = j;
      while (j < n && (isIdentPart(line[j]!) || line[j] === "-" || line[j] === ":" || line[j] === ".")) {
        j += 1;
      }
      if (j > nameStart) {
        pushToken(out, line.slice(start, nameStart), "plain");
        const tagName = line.slice(nameStart, j);
        const isComponent = /^[A-Z]/.test(tagName);
        pushToken(out, tagName, isComponent ? "type" : "tag");
        i = j;
        continue;
      }
    }

    // CSS custom properties / selectors / at-rules
    if (lang === "css" && ch === "@") {
      let j = i + 1;
      while (j < n && (isIdentPart(line[j]!) || line[j] === "-")) j += 1;
      pushToken(out, line.slice(i, j), "keyword");
      i = j;
      continue;
    }

    // Numbers
    if (isDigit(ch) && (i === 0 || !isIdentPart(line[i - 1]!))) {
      let j = i + 1;
      while (j < n && /[0-9a-fA-FxXoObB._]/.test(line[j]!)) j += 1;
      if (lang === "css") {
        while (j < n && /[a-zA-Z%]/.test(line[j]!)) j += 1;
      }
      pushToken(out, line.slice(i, j), "number");
      i = j;
      continue;
    }

    // Identifiers, keywords, types, YAML/CSS properties
    if (isIdentStart(ch) || (lang === "css" && ch === "-" && next === "-")) {
      let j = i + 1;
      while (
        j < n &&
        (isIdentPart(line[j]!) || ((lang === "css" || lang === "yaml") && line[j] === "-"))
      ) {
        j += 1;
      }
      const word = line.slice(i, j);
      if (keywords?.has(word)) {
        pushToken(out, word, "keyword");
      } else if (
        (lang === "yaml" || lang === "css") &&
        line[j] === ":" &&
        line[j + 1] !== ":"
      ) {
        pushToken(out, word, "property");
      } else if (
        (lang === "ts" || lang === "go" || lang === "rust") &&
        /^[A-Z][A-Za-z0-9_]*$/.test(word) &&
        !/^[A-Z0-9_]+$/.test(word)
      ) {
        pushToken(out, word, "type");
      } else {
        pushToken(out, word, "plain");
      }
      i = j;
      continue;
    }

    pushToken(out, ch, "plain");
    i += 1;
  }

  return out;
}

/**
 * Splits syntax tokens across literal search match ranges so code lines
 * retain syntax colors while rendering exact `<mark>` highlights.
 */
export function splitTokensWithMatches(
  tokens: readonly SyntaxToken[],
  matches: readonly LineMatchRange[],
): readonly HighlightedSegment[] {
  if (matches.length === 0) {
    return tokens.map((tok) => ({
      text: tok.text,
      kind: tok.kind,
      matchIdx: null,
    }));
  }

  const out: HighlightedSegment[] = [];
  let offset = 0;
  let mIdx = 0;

  for (const tok of tokens) {
    const tokStart = offset;
    const tokEnd = offset + tok.text.length;
    offset = tokEnd;

    let pos = tokStart;
    while (mIdx < matches.length && matches[mIdx]!.end <= tokStart) {
      mIdx += 1;
    }

    let scan = mIdx;
    while (scan < matches.length && matches[scan]!.start < tokEnd) {
      const m = matches[scan]!;
      const segStart = Math.max(pos, m.start);
      const segEnd = Math.min(tokEnd, m.end);
      if (segStart > pos) {
        out.push({
          text: tok.text.slice(pos - tokStart, segStart - tokStart),
          kind: tok.kind,
          matchIdx: null,
        });
      }
      if (segEnd > segStart) {
        out.push({
          text: tok.text.slice(segStart - tokStart, segEnd - tokStart),
          kind: tok.kind,
          matchIdx: m.matchIdx,
        });
      }
      pos = segEnd;
      if (m.end <= tokEnd) {
        scan += 1;
      } else {
        break;
      }
    }

    if (pos < tokEnd) {
      out.push({
        text: tok.text.slice(pos - tokStart),
        kind: tok.kind,
        matchIdx: null,
      });
    }
  }

  return out;
}

export function syntaxTokenColorClass(kind: SyntaxTokenKind): string {
  switch (kind) {
    case "keyword":
      return "text-[#c8a3f0]";
    case "string":
      return "text-[#96d6b0]";
    case "comment":
      return "text-[#73726c]";
    case "number":
      return "text-[#e7b976]";
    case "type":
      return "text-[#8ec5f5]";
    case "property":
      return "text-[#b7d6f0]";
    case "tag":
      return "text-[#e09b88]";
    default:
      return "";
  }
}
