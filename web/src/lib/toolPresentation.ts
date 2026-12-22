import {
  classifySubagentControlTool,
  formatRussianStepCount,
  formatToolSummary,
  isSubagentLaunchTool,
  redactSecretsInSummary,
  type ToolCallCategory,
  type XRayActionItem,
  type XRayThinking,
  type XRayToolCall,
} from "./xray.js";

export { classifySubagentControlTool, isSubagentLaunchTool };

export interface SubjectSegment {
  readonly text: string;
  readonly tone: "bright" | "dim";
}

export interface StationChip {
  readonly text: string;
  readonly tone: "plain" | "ok" | "bad" | "pass" | "fail" | "warn";
  readonly title?: string;
}

export interface ParsedScriptArg {
  readonly text: string;
  readonly dim: boolean;
}

export interface ParsedScriptLine {
  readonly envPrefix: string;
  readonly prog: string;
  readonly args: readonly ParsedScriptArg[];
}

export interface ParsedShellCommand {
  readonly parsed: boolean;
  readonly title: string;
  readonly context: readonly StationChip[];
  readonly scriptLines: readonly ParsedScriptLine[];
  readonly moreScriptCount: number;
  readonly firstProg: string;
  readonly firstQuery: string | null;
}

export interface ToolStationView {
  readonly verb: string;
  readonly subjectParts: readonly SubjectSegment[];
  readonly schedulePrompt?: string;
  readonly fullTooltip: string;
  readonly chips: readonly StationChip[];
  readonly scriptLines: readonly ParsedScriptLine[];
  readonly moreScriptCount: number;
}

export interface ActiveActionCaption {
  readonly verb: string;
  readonly detail: string;
}

export type ToolDisplayCategory = ToolCallCategory | "wait" | "skill";

export interface SkillReadInfo {
  readonly name: string;
  readonly rawPath: string;
  readonly displayPath: string;
}

export type ExpandedActionEntry =
  | { readonly kind: "action"; readonly action: XRayActionItem }
  | {
      readonly kind: "read_batch";
      readonly id: string;
      readonly tools: readonly XRayToolCall[];
    }
  | {
      readonly kind: "skill_batch";
      readonly id: string;
      readonly tools: readonly XRayToolCall[];
    };

const ANSI_RE = new RegExp(`${String.fromCharCode(27)}\\[[0-9;]*[A-Za-z]`, "g");
const ENV_ASSIGN_RE = /^([A-Za-z_][A-Za-z0-9_]*)=(.*)$/s;
const SECRET_ENV_NAME_RE =
  /(KEY|TOKEN|SECRET|PASSWORD|PASSWD|PASS|CREDENTIAL|AUTH|COOKIE|BEARER)/i;
const SHELL_WRAPPER_RE =
  /^(?:(?:\/usr\/bin\/)?env[ \t]+)?(?:\/[^\s'"]+\/)?(?:ba|z|da|k|a)?sh(?:[ \t]+(?:--login|-[A-Za-z]*))*[ \t]+(-[A-Za-z]*c[A-Za-z]*)[ \t]+([\s\S]+)$/;
const FILE_PREFIX_RE = /^(?:File|Read|Edit|Write|View|Open|Inspect)\s+/i;

const KUBE_PROGS = new Set(["kubectl", "helm", "k9s", "kustomize", "oc"]);
const SSH_PROGS = new Set(["ssh", "scp", "rsync", "sftp"]);
const SCRIPT_PROGS = new Set([
  "node",
  "python",
  "python3",
  "go",
  "npm",
  "npx",
  "pnpm",
  "yarn",
  "bun",
  "deno",
  "uv",
  "pytest",
  "vitest",
  "jest",
  "ruby",
  "perl",
  "make",
  "cargo",
  "tsx",
  "bash",
  "sh",
  "zsh",
]);
const INSPECT_PROGS = new Set([
  "rg",
  "grep",
  "egrep",
  "fgrep",
  "find",
  "fd",
  "ls",
  "cat",
  "sed",
  "awk",
  "wc",
  "head",
  "tail",
  "tree",
  "stat",
  "file",
  "du",
  "df",
  "sort",
  "uniq",
  "jq",
  "yq",
  "cut",
  "tr",
  "diff",
  "less",
]);
const HTTP_PROGS = new Set(["curl", "grpcurl", "wget", "http", "httpie"]);
const COMPOUND_START: Record<string, string> = {
  for: "for loop",
  select: "select loop",
  while: "while loop",
  until: "until loop",
  if: "if",
  case: "case",
  "{": "block",
};
const COMPOUND_OPEN = new Set(["for", "while", "until", "if", "case", "select", "{"]);
const COMPOUND_CLOSE = new Set(["done", "fi", "esac", "}"]);
const COMPOUND_KEYWORD = new Set(["then", "do", "else", "elif", "!", "time"]);
const UNEXPECTED_LEADING = new Set(["do", "then", "else", "elif", "fi", "done", "esac", "}", ";;", "in"]);
const KUBE_VALUE_FLAGS = new Set([
  "-n",
  "--namespace",
  "--context",
  "-f",
  "-o",
  "-l",
  "--kubeconfig",
  "--kube-context",
  "--kube-apiserver",
  "-c",
  "--container",
  "--selector",
  "-p",
  "--output",
]);
const RG_VALUE_FLAGS = new Set([
  "-g",
  "--glob",
  "-t",
  "--type",
  "-T",
  "--type-not",
  "-m",
  "--max-count",
  "-A",
  "-B",
  "-C",
  "--context",
  "--max-depth",
  "--color",
  "-e",
  "--regexp",
]);

const FD_VALUE_FLAGS = new Set([
  "-d",
  "--max-depth",
  "--min-depth",
  "--exact-depth",
  "-t",
  "--type",
  "-e",
  "--extension",
  "-E",
  "--exclude",
  "-c",
  "--color",
  "--base-directory",
  "--search-path",
  "-S",
  "--size",
  "-j",
  "--threads",
]);

const SHELL_SEARCH_PROGS = new Set(["rg", "grep", "egrep", "fgrep", "fd"]);
const SHELL_READ_PROGS = new Set(["head", "tail", "cat", "sed", "bat", "nl"]);

type ShellFamily = "git" | "kube" | "ssh" | "script" | "inspect" | "http" | "other";

const FAMILY_GROUP_NAME: Record<ShellFamily, string> = {
  git: "git",
  kube: "kubectl",
  ssh: "ssh",
  script: "scripts",
  inspect: "inspect",
  http: "http",
  other: "shell",
};

function isFlag(word: string): boolean {
  return /^--?[A-Za-z]/.test(word);
}

function truncateText(text: string, maxLen = 44): string {
  return text.length > maxLen ? `${text.slice(0, maxLen - 1)}…` : text;
}

function collapseWs(text: string): string {
  return text.replace(ANSI_RE, "").replace(/\s+/g, " ").trim();
}

function baseName(raw: string): string {
  const trimmed = raw.replace(/\/+$/, "");
  return trimmed.split("/").pop() ?? trimmed;
}

function progBase(raw: string): string {
  const tail = raw.split("/").pop() ?? raw;
  return tail || raw;
}

function classifyFamily(prog: string): ShellFamily {
  if (prog === "git") return "git";
  if (KUBE_PROGS.has(prog)) return "kube";
  if (SSH_PROGS.has(prog)) return "ssh";
  if (SCRIPT_PROGS.has(prog)) return "script";
  if (INSPECT_PROGS.has(prog)) return "inspect";
  if (HTTP_PROGS.has(prog)) return "http";
  return "other";
}

export function shortenDirPath(raw: string): string {
  let clean = raw.trim().replace(/^["']|["']$/g, "");
  clean = clean
    .replace(/^\$HOME(?=\/|$)/, "~")
    .replace(/^\/(?:Users|home)\/[^/]+(?=\/|$)/, "~")
    .replace(/^\/root(?=\/|$)/, "~");
  const taskMatch = /^~\/\.agent-kit\/tasks\/([^/]+)\/([^/]+)(\/.*)?$/.exec(clean);
  if (taskMatch) {
    const rest = taskMatch[3] && taskMatch[3] !== "/" ? taskMatch[3] : "";
    const shortRest = rest.length > 24 ? `/…${rest.slice(-20)}` : rest;
    return `${taskMatch[2]}${shortRest}`;
  }
  if (clean.length > 34) {
    const segs = clean.split("/").filter(Boolean);
    if (segs.length > 2) {
      return `…/${segs.slice(-2).join("/")}`;
    }
  }
  return clean || "/";
}

function shortenPathArg(raw: string): string {
  if (raw.length <= 28 || (raw.match(/\//g) ?? []).length < 2) return raw;
  const unquoted = raw.replace(/^["']|["']$/g, "");
  const normalized = unquoted.replace(/^\/(?:Users|home)\/[^/]+(?=\/|$)/, "~");
  const segs = normalized.split("/").filter(Boolean);
  if (segs.length <= 3) return normalized;
  return `…/${segs.slice(-3).join("/")}`;
}

/**
 * Strips driver prefixes (`File `, `Read `), collapses relative traversal noise (`../../../`)
 * and user home directories, and splits into dim directory + bright filename segments.
 */
export function parseCleanPath(rawPath: string): {
  readonly dir: string;
  readonly name: string;
  readonly full: string;
  readonly parts: readonly SubjectSegment[];
} {
  const safe = collapseWs(redactSecretsInSummary(rawPath));
  let cleaned = safe.replace(FILE_PREFIX_RE, "").trim();
  // Strip stray quoting around extracted paths (e.g. `"internal/store/streams.go"`).
  cleaned = cleaned.replace(/^["'`]+|["'`]+$/g, "").trim();
  // Strip noisy leading relative traversals emitted relative to session subdirs.
  cleaned = cleaned.replace(/^(?:\.\.\/)+/, "");
  cleaned = cleaned
    .replace(/^\/?(?:Users|home)\/[^/]+(?=\/|$)/, "~")
    .replace(/^\/?root(?=\/|$)/, "~");

  // Drop common `~/repos/<repo>/` or `repos/<repo>/` wrapper prefix.
  const reposMatch = /^(?:~\/)?repos\/([^/]+)\/(.+)$/.exec(cleaned);
  if (reposMatch) {
    cleaned = `${reposMatch[1]}/${reposMatch[2]}`;
  }

  const slash = cleaned.lastIndexOf("/");
  if (slash < 0) {
    return {
      dir: "",
      name: cleaned,
      full: safe,
      parts: [{ text: cleaned, tone: "bright" }],
    };
  }

  let dir = cleaned.slice(0, slash + 1);
  const name = cleaned.slice(slash + 1);
  if (dir.length > 42) {
    const segs = dir.split("/").filter(Boolean);
    if (segs.length > 2) {
      dir = `…/${segs.slice(-2).join("/")}/`;
    }
  }
  const parts: SubjectSegment[] = name
    ? [
        { text: dir, tone: "dim" },
        { text: name, tone: "bright" },
      ]
    : [{ text: dir, tone: "bright" }];

  return { dir, name: name || dir, full: safe, parts };
}

function unquoteShellArg(body: string): string | null {
  let out = "";
  let i = 0;
  let sawQuote = false;
  while (i < body.length) {
    const ch = body.charAt(i);
    if (ch === "'") {
      sawQuote = true;
      i += 1;
      let closed = false;
      while (i < body.length) {
        if (body.charAt(i) === "'") {
          closed = true;
          i += 1;
          break;
        }
        out += body.charAt(i);
        i += 1;
      }
      if (!closed) {
        return body.endsWith("…") || body.endsWith("...") ? out : null;
      }
      continue;
    }
    if (ch === '"') {
      sawQuote = true;
      i += 1;
      let closed = false;
      while (i < body.length) {
        const cur = body.charAt(i);
        if (cur === "\\") {
          if (i + 1 >= body.length) break;
          const next = body.charAt(i + 1);
          if (next === '"' || next === "\\" || next === "$" || next === "`") {
            out += next;
          } else if (next !== "\n") {
            out += cur + next;
          }
          i += 2;
          continue;
        }
        if (cur === '"') {
          closed = true;
          i += 1;
          break;
        }
        out += cur;
        i += 1;
      }
      if (!closed) {
        return body.endsWith("…") || body.endsWith("...") ? out : null;
      }
      continue;
    }
    if (ch === "\\") {
      if (i + 1 < body.length) {
        out += body.charAt(i + 1);
        i += 2;
        continue;
      }
    }
    if (/\s/.test(ch)) {
      // Unquoted whitespace means this wasn't a single shell-quoted arg.
      return sawQuote ? null : body;
    }
    out += ch;
    i += 1;
  }
  return out;
}

function unwrapShellCommand(raw: string): string {
  let current = raw.trim();
  for (let depth = 0; depth < 3; depth += 1) {
    const match = SHELL_WRAPPER_RE.exec(current);
    if (!match) return current;
    const body = (match[2] ?? "").trim();
    if (!body) return current;
    const quote = body.charAt(0);
    if (quote === "'" || quote === '"') {
      const unquoted = unquoteShellArg(body);
      if (unquoted && unquoted.trim() !== "") {
        current = unquoted.trim();
        continue;
      }
      return current;
    }
    // Unquoted argv-joined shell command (e.g. "/bin/zsh -lc export FOO=1 && git status")
    current = body;
  }
  return current;
}

function scanBalancedParens(src: string, start: number): number {
  let depth = 0;
  let i = start;
  while (i < src.length) {
    const ch = src.charAt(i);
    if (ch === "\\") {
      i += 2;
      continue;
    }
    if (ch === "'") {
      const end = src.indexOf("'", i + 1);
      i = end < 0 ? src.length : end + 1;
      continue;
    }
    if (ch === '"') {
      i += 1;
      while (i < src.length && src.charAt(i) !== '"') {
        i += src.charAt(i) === "\\" ? 2 : 1;
      }
      i += 1;
      continue;
    }
    if (ch === "(") depth += 1;
    else if (ch === ")") {
      depth -= 1;
      if (depth <= 0) return i + 1;
    }
    i += 1;
  }
  return src.length;
}

interface ShellWord {
  readonly raw: string;
  readonly value: string;
}

function tokenizeSegment(seg: string): ShellWord[] {
  const words: ShellWord[] = [];
  let raw = "";
  let value = "";
  let active = false;
  const flush = () => {
    if (active) {
      words.push({ raw, value });
      raw = "";
      value = "";
      active = false;
    }
  };
  let i = 0;
  while (i < seg.length) {
    const ch = seg.charAt(i);
    if (ch === " " || ch === "\t" || ch === "\n") {
      flush();
      i += 1;
      continue;
    }
    if (ch === "|" && seg.charAt(i + 1) !== "|") {
      flush();
      words.push({ raw: "|", value: "|" });
      i += seg.charAt(i + 1) === "&" ? 2 : 1;
      continue;
    }
    active = true;
    if (ch === "\\") {
      raw += ch + seg.charAt(i + 1);
      value += seg.charAt(i + 1);
      i += 2;
      continue;
    }
    if (ch === "'") {
      const end = seg.indexOf("'", i + 1);
      const stop = end < 0 ? seg.length : end;
      raw += seg.slice(i, stop + 1);
      value += seg.slice(i + 1, stop);
      i = stop + 1;
      continue;
    }
    if (ch === '"') {
      let j = i + 1;
      let inner = "";
      while (j < seg.length && seg.charAt(j) !== '"') {
        if (seg.charAt(j) === "\\") {
          inner += seg.charAt(j + 1);
          j += 2;
        } else if (seg.charAt(j) === "$" && seg.charAt(j + 1) === "(") {
          const end = scanBalancedParens(seg, j + 1);
          inner += seg.slice(j, end);
          j = end;
        } else {
          inner += seg.charAt(j);
          j += 1;
        }
      }
      raw += seg.slice(i, j + 1);
      value += inner;
      i = j + 1;
      continue;
    }
    if ((ch === "$" && seg.charAt(i + 1) === "(") || ch === "(") {
      const end = scanBalancedParens(seg, ch === "$" ? i + 1 : i);
      raw += seg.slice(i, end);
      value += seg.slice(i, end);
      i = end;
      continue;
    }
    raw += ch;
    value += ch;
    i += 1;
  }
  flush();
  return words;
}

function compoundDelta(seg: string): number {
  const words = tokenizeSegment(seg);
  let delta = 0;
  let atCmdStart = true;
  for (const w of words) {
    if (w.raw === "|") {
      atCmdStart = true;
      continue;
    }
    if (atCmdStart) {
      if (COMPOUND_KEYWORD.has(w.raw)) continue;
      if (COMPOUND_OPEN.has(w.raw)) delta += 1;
      else if (COMPOUND_CLOSE.has(w.raw)) delta -= 1;
      atCmdStart = false;
    }
  }
  return delta;
}

function splitShellSegments(src: string): string[] {
  const segs: string[] = [];
  const seps: string[] = [];
  let cur = "";
  let pendingSep = "";
  const push = () => {
    const trimmed = cur.trim();
    if (trimmed !== "") {
      segs.push(trimmed);
      seps.push(segs.length === 1 ? "" : pendingSep || "\n");
      pendingSep = "";
    }
    cur = "";
  };
  let i = 0;
  let atWordStart = true;
  while (i < src.length) {
    const ch = src.charAt(i);
    const next = src.charAt(i + 1);
    if (ch === "\\") {
      if (next === "\n") {
        cur += " ";
        i += 2;
        continue;
      }
      cur += ch + next;
      i += 2;
      atWordStart = false;
      continue;
    }
    if (ch === "'") {
      const end = src.indexOf("'", i + 1);
      const stop = end < 0 ? src.length : end + 1;
      cur += src.slice(i, stop);
      i = stop;
      atWordStart = false;
      continue;
    }
    if (ch === '"') {
      let j = i + 1;
      while (j < src.length && src.charAt(j) !== '"') {
        if (src.charAt(j) === "\\") j += 2;
        else if (src.charAt(j) === "$" && src.charAt(j + 1) === "(") {
          j = scanBalancedParens(src, j + 1);
        } else {
          j += 1;
        }
      }
      const stop = Math.min(j + 1, src.length);
      cur += src.slice(i, stop);
      i = stop;
      atWordStart = false;
      continue;
    }
    if (ch === "`") {
      const end = src.indexOf("`", i + 1);
      const stop = end < 0 ? src.length : end + 1;
      cur += src.slice(i, stop);
      i = stop;
      atWordStart = false;
      continue;
    }
    if ((ch === "$" && next === "(") || ch === "(") {
      const end = scanBalancedParens(src, ch === "$" ? i + 1 : i);
      cur += src.slice(i, end);
      i = end;
      atWordStart = false;
      continue;
    }
    if (ch === "#" && atWordStart) {
      const nl = src.indexOf("\n", i);
      i = nl < 0 ? src.length : nl;
      continue;
    }
    if (ch === "\n") {
      push();
      if (pendingSep === "") pendingSep = "\n";
      i += 1;
      atWordStart = true;
      continue;
    }
    if (ch === ";" || (ch === "&" && next === "&") || (ch === "|" && next === "|")) {
      push();
      const op = ch === ";" ? (next === ";" ? ";;" : ";") : ch + next;
      if (pendingSep === "" || pendingSep === "\n") pendingSep = op;
      i += op.length;
      atWordStart = true;
      continue;
    }
    cur += ch;
    atWordStart = ch === " " || ch === "\t";
    i += 1;
  }
  push();

  const merged: string[] = [];
  let depth = 0;
  segs.forEach((seg, idx) => {
    const delta = compoundDelta(seg);
    if (depth > 0 && merged.length > 0) {
      const sep = seps[idx] ?? "\n";
      merged[merged.length - 1] +=
        sep === "\n" ? `\n${seg}` : sep === ";" || sep === ";;" ? `${sep} ${seg}` : ` ${sep} ${seg}`;
    } else {
      merged.push(seg);
    }
    depth = Math.max(0, depth + delta);
  });
  return merged;
}

interface AnalyzedSegment {
  readonly text: string;
  readonly words: readonly ShellWord[];
  readonly env: ReadonlyArray<{ readonly name: string; readonly value: string; readonly raw: string }>;
  readonly progAt: number;
  readonly prog: string;
  readonly cmdWords: readonly ShellWord[];
  readonly heredoc: boolean;
  readonly compound: string | null;
}

function analyzeSegment(text: string): AnalyzedSegment {
  const words = tokenizeSegment(text);
  const env: Array<{ name: string; value: string; raw: string }> = [];
  let progAt = 0;
  while (progAt < words.length) {
    const w = words[progAt];
    const m = w ? ENV_ASSIGN_RE.exec(w.raw) : null;
    if (!w || !m) break;
    env.push({ name: m[1] ?? "", value: m[2] ?? "", raw: w.raw });
    progAt += 1;
  }
  const pipeIdx = words.findIndex((w, idx) => idx >= progAt && w.raw === "|");
  const cmdWords = words.slice(progAt, pipeIdx < 0 ? words.length : pipeIdx);
  const firstRaw = words[progAt]?.raw ?? "";
  const compound =
    progAt === 0 && firstRaw.startsWith("(")
      ? "subshell"
      : env.length === 0
        ? (COMPOUND_START[firstRaw] ?? null)
        : null;
  return {
    text,
    words,
    env,
    progAt,
    prog: progBase(words[progAt]?.value ?? ""),
    cmdWords,
    heredoc: /<<-?[ \t]*[\\'"]?[A-Za-z_]/.test(text),
    compound,
  };
}

function isEchoSeparator(seg: AnalyzedSegment): boolean {
  if ((seg.prog !== "echo" && seg.prog !== "printf") || seg.env.length > 0 || seg.progAt !== 0) {
    return false;
  }
  return seg.words
    .slice(1)
    .every((w) => /^-[neE]+$/.test(w.raw) || /^(["']?)(?:[-=\s]|\\n)*\1$/.test(w.raw));
}

function formatEnvChip(name: string, value: string): StationChip {
  const cleanVal = value.replace(/^["']|["']$/g, "");
  if (name === "KUBECONFIG") {
    const shortName = (cleanVal.split("/").filter(Boolean).pop() ?? cleanVal).replace(
      /\.(ya?ml|conf|cfg)$/i,
      "",
    );
    return { text: `kube: ${shortName || cleanVal}`, tone: "plain", title: `KUBECONFIG=${cleanVal}` };
  }
  if (SECRET_ENV_NAME_RE.test(name) || cleanVal === "[REDACTED]") {
    return { text: `${name}=[REDACTED]`, tone: "plain" };
  }
  const shortVal = cleanVal.length > 14 ? `${cleanVal.slice(0, 12)}…` : cleanVal;
  return cleanVal.length > 14
    ? { text: `${name}=${shortVal}`, tone: "plain", title: `${name}=${cleanVal}` }
    : { text: `${name}=${shortVal}`, tone: "plain" };
}

function extractInspectQuery(prog: string, args: readonly string[]): string | null {
  if (prog === "rg" || prog === "grep" || prog === "egrep" || prog === "fgrep") {
    if (args.includes("--files")) {
      const target = args.find((a) => !isFlag(a));
      return target ? `--files ${shortenDirPath(target)}` : "--files";
    }
    for (let i = 0; i < args.length; i += 1) {
      const cur = args[i] ?? "";
      if (RG_VALUE_FLAGS.has(cur)) {
        if (cur === "-e" || cur === "--regexp") {
          return args[i + 1] ?? null;
        }
        i += 1;
        continue;
      }
      if (!isFlag(cur)) return cur;
    }
  }
  if (prog === "fd") {
    for (let i = 0; i < args.length; i += 1) {
      const cur = args[i] ?? "";
      if (FD_VALUE_FLAGS.has(cur)) {
        i += 1;
        continue;
      }
      if (!isFlag(cur)) return cur;
    }
  }
  return null;
}

function summarizeSingleSegment(seg: AnalyzedSegment): string {
  const prog = seg.prog;
  const args = seg.cmdWords.slice(1).map((w) => w.value);
  const family = classifyFamily(prog);

  if (prog === "") return "shell";
  if (seg.compound) return `shell · ${seg.compound}`;

  if (family === "git") {
    const rest: string[] = [];
    for (let i = 0; i < args.length; i += 1) {
      const cur = args[i] ?? "";
      if (cur === "-C" || cur === "-c" || cur === "--git-dir" || cur === "--work-tree") {
        i += 1;
        continue;
      }
      if (rest.length === 0 && isFlag(cur)) continue;
      rest.push(cur);
    }
    const label = truncateText(rest.slice(0, 3).join(" "));
    return `git · ${label || "git"}`;
  }

  if (family === "kube") {
    const rest: string[] = [];
    for (let i = 0; i < args.length && rest.length < 2; i += 1) {
      const cur = args[i] ?? "";
      if (KUBE_VALUE_FLAGS.has(cur)) {
        i += 1;
        continue;
      }
      if (!isFlag(cur)) rest.push(cur);
    }
    return `${prog} · ${truncateText(rest.join(" ")) || prog}`;
  }

  if (prog === "ssh") {
    const skip = new Set(["-p", "-i", "-o", "-l", "-F", "-J", "-L", "-R", "-D", "-b", "-c"]);
    let host: string | null = null;
    let i = 0;
    for (; i < args.length; i += 1) {
      const cur = args[i] ?? "";
      if (skip.has(cur)) {
        i += 1;
        continue;
      }
      if (!isFlag(cur)) {
        host = cur;
        i += 1;
        break;
      }
    }
    const remote = args.slice(i).find((a) => !isFlag(a));
    const hostLabel = host ? (host.split("@").pop() ?? host) : "";
    const cmdLabel = remote ? (remote.split(/\s+/)[0] ?? remote) : "";
    return `ssh ${hostLabel}${cmdLabel ? ` · ${truncateText(cmdLabel, 28)}` : ""}`.trim();
  }

  if (family === "ssh") {
    const last = [...args].reverse().find((a) => !isFlag(a));
    const cleaned = last ? last.replace(/^[^@/:]+@/, "").replace(/\/+$/, "") : "";
    return `${prog} · ${truncateText(cleaned.includes(":") ? cleaned : baseName(cleaned))}`.replace(
      / · $/,
      "",
    );
  }

  if (family === "script") {
    const dirValueFlags = new Set([
      "-C",
      "--prefix",
      "--cwd",
      "--dir",
      "--directory",
      "--manifest-path",
      "--project",
      "--workspace",
      "-w",
      "-f",
      "--file",
    ]);
    const positional: string[] = [];
    for (let i = 0; i < args.length; i += 1) {
      const cur = args[i] ?? "";
      if (cur === "--") break;
      if (dirValueFlags.has(cur)) {
        i += 1;
        continue;
      }
      if (!isFlag(cur)) positional.push(cur);
    }
    const firstArg = positional[0];
    const inline =
      seg.heredoc ||
      args.includes("-e") ||
      args.includes("-c") ||
      args.includes("-") ||
      args.includes("--eval") ||
      args.includes("-p");
    if (
      ["node", "python", "python3", "ruby", "perl", "deno", "tsx", "bash", "sh", "zsh"].includes(
        prog,
      ) &&
      (inline || firstArg === undefined)
    ) {
      return `${prog} script`;
    }
    if (["node", "python", "python3", "tsx", "bash", "sh"].includes(prog)) {
      return `${prog} · ${baseName(firstArg ?? "")}`;
    }
    const sub = positional
      .slice(0, 3)
      .map((a) => (a.includes("/") && !a.startsWith("./") ? shortenDirPath(a) : a))
      .join(" ");
    return `${prog} · ${truncateText(sub, 72) || prog}`;
  }

  if (family === "inspect") {
    const query = extractInspectQuery(prog, args);
    if (query) {
      return `${prog} · ${truncateText(query, 38)}`;
    }
    const nonFlags = args.filter((a) => !isFlag(a));
    const takeLast = ["ls", "cat", "head", "tail", "wc", "stat", "file", "du"].includes(prog);
    const chosen = takeLast ? (nonFlags[nonFlags.length - 1] ?? "") : (nonFlags[0] ?? "");
    const pretty =
      ["ls", "cat", "head", "tail", "wc"].includes(prog) && chosen
        ? baseName(chosen)
        : chosen.includes("/")
          ? shortenDirPath(chosen)
          : chosen;
    return `${prog}${pretty ? ` · ${truncateText(pretty, 38)}` : ""}`;
  }

  if (family === "http") {
    const url = args.find(
      (a) =>
        /^(https?:\/\/|grpc:\/\/)?[\w.-]+(:\d+)?(\/|$)/.test(a) &&
        !isFlag(a) &&
        (a.includes(".") || a.includes(":") || a.includes("/")),
    );
    const shortUrl = url ? url.replace(/^[a-z]+:\/\//, "").replace(/\?.*$/, "") : "";
    return `${prog}${shortUrl ? ` · ${truncateText(shortUrl, 40)}` : ""}`;
  }

  const first = args.find((a) => !isFlag(a));
  return `${prog}${first ? ` · ${truncateText(first, 32)}` : ""}`;
}

function detectTestResultChip(
  output: string | undefined,
  scriptLines: readonly ParsedScriptLine[],
  exitCode?: number,
): StationChip | null {
  if (!output) return null;
  const progs = new Set(scriptLines.map((l) => l.prog));
  const clean = output.replace(ANSI_RE, "");

  // Vitest / Jest summary line: "Tests  12 passed (12)" or "2 failed | 10 passed"
  if (progs.has("npm") || progs.has("pnpm") || progs.has("yarn") || progs.has("vitest") || progs.has("jest")) {
    const failMatch = /\b(\d+)\s+failed\b/i.exec(clean);
    if (failMatch) {
      return { text: `FAIL ${failMatch[1]}`, tone: "fail" };
    }
    const passMatch = /\bTests\s+(\d+)\s+passed\b/i.exec(clean);
    if (passMatch && (exitCode === undefined || exitCode === 0)) {
      return { text: `PASS ${passMatch[1]}`, tone: "pass" };
    }
  }

  // Go test summary lines: "--- PASS:" / "--- FAIL:" / "ok  pkg"
  if (progs.has("go")) {
    const failCount = (clean.match(/^---\s+FAIL:/gm) ?? []).length;
    if (failCount > 0) {
      return { text: `FAIL ${failCount}`, tone: "fail" };
    }
    const okPkgs = (clean.match(/^ok\s+\S+/gm) ?? []).length;
    if (okPkgs > 0 && (exitCode === undefined || exitCode === 0)) {
      return { text: `PASS ${okPkgs} pkg`, tone: "pass" };
    }
  }

  // Pytest summary line: "12 passed" / "1 failed, 11 passed"
  if (progs.has("pytest") || progs.has("uv") || progs.has("python") || progs.has("python3")) {
    const failMatch = /\b(\d+)\s+failed\b/i.exec(clean);
    if (failMatch) return { text: `FAIL ${failMatch[1]}`, tone: "fail" };
    const passMatch = /\b(\d+)\s+passed\b/i.exec(clean);
    if (passMatch && (exitCode === undefined || exitCode === 0)) {
      return { text: `PASS ${passMatch[1]}`, tone: "pass" };
    }
  }

  return null;
}

export function parseShellCommand(
  rawCommand: string,
  output?: string,
  exitCode?: number,
): ParsedShellCommand {
  const safeRaw = redactSecretsInSummary(rawCommand);
  const unwrapped = unwrapShellCommand(safeRaw);
  const fallback: ParsedShellCommand = {
    parsed: false,
    title: truncateText(collapseWs(unwrapped), 60),
    context: [],
    scriptLines: [],
    moreScriptCount: 0,
    firstProg: "",
    firstQuery: null,
  };

  try {
    const rawSegs = splitShellSegments(unwrapped);
    let segs = rawSegs
      .map((s) => analyzeSegment(s))
      .filter((s) => s.words.length > 0 && !isEchoSeparator(s));

    if (
      segs.length === 0 ||
      segs.some((s) => UNEXPECTED_LEADING.has(s.words[s.progAt]?.raw ?? ""))
    ) {
      return fallback;
    }

    const context: StationChip[] = [];
    const seenChipText = new Set<string>();
    const addChip = (chip: StationChip) => {
      if (!seenChipText.has(chip.text)) {
        seenChipText.add(chip.text);
        context.push(chip);
      }
    };

    // Drop leading shell setup boilerplate (`export ...`, `unset ...`, `set -...`)
    // whenever a substantive command follows.
    const SHELL_BOILERPLATE_PROGS = new Set(["export", "unset", "set", "shopt", "setopt"]);
    while (segs.length > 1 && segs[0] && SHELL_BOILERPLATE_PROGS.has(segs[0].prog)) {
      segs = segs.slice(1);
    }

    // Extract leading `cd <dir>`
    let cdDir: string | null = null;
    const first = segs[0];
    if (
      first &&
      first.prog === "cd" &&
      first.cmdWords.length === 2 &&
      first.env.length === 0 &&
      first.words.length === 2
    ) {
      cdDir = first.cmdWords[1]?.value ?? null;
      segs = segs.slice(1);
    }
    while (segs.length > 1 && segs[0] && SHELL_BOILERPLATE_PROGS.has(segs[0].prog)) {
      segs = segs.slice(1);
    }
    if (cdDir !== null) {
      const dir = cdDir;
      segs = segs.filter(
        (s) =>
          s.prog !== "cd" ||
          s.cmdWords.length !== 2 ||
          s.words.length !== 2 ||
          s.cmdWords[1]?.value !== dir,
      );
      addChip({ text: `in ${shortenDirPath(dir)}`, tone: "plain", title: dir });
    }

    if (segs.length === 0) {
      return {
        parsed: true,
        title: `cd · ${shortenDirPath(cdDir ?? "")}`,
        context,
        scriptLines: [],
        moreScriptCount: 0,
        firstProg: "cd",
        firstQuery: null,
      };
    }

    // Shared env vars across all segments
    const sharedEnv = (segs[0]?.env ?? []).filter((e) =>
      segs.every((s) => s.env.some((x) => x.name === e.name && x.value === e.value)),
    );
    for (const e of sharedEnv) {
      addChip(formatEnvChip(e.name, e.value));
    }

    // Shared `git -C <dir>` across all git segments
    const gitDirs = segs
      .filter((s) => s.prog === "git")
      .map((s) => (s.cmdWords[1]?.value === "-C" ? (s.cmdWords[2]?.value ?? null) : null));
    const sharedGitDir =
      gitDirs.length > 0 && gitDirs.every((d) => d !== null && d === gitDirs[0])
        ? (gitDirs[0] ?? null)
        : null;
    if (sharedGitDir !== null) {
      addChip({
        text: `in ${shortenDirPath(sharedGitDir)}`,
        tone: "plain",
        title: sharedGitDir,
      });
    }

    // Build clean script lines
    const allLines: ParsedScriptLine[] = segs.map((seg) => {
      if (seg.compound) {
        return {
          envPrefix: "",
          prog: seg.compound,
          args: [{ text: truncateText(collapseWs(seg.text), 70), dim: true }],
        };
      }
      const envPrefix = seg.env
        .filter((e) => !sharedEnv.some((sh) => sh.name === e.name && sh.value === e.value))
        .map((e) =>
          SECRET_ENV_NAME_RE.test(e.name) ? `${e.name}=[REDACTED]` : shortenPathArg(e.raw),
        )
        .join(" ");

      let cmdSlice = seg.words.slice(seg.progAt);
      const prog = progBase(cmdSlice[0]?.value ?? "");
      if (prog === "git" && sharedGitDir !== null && cmdSlice[1]?.value === "-C") {
        cmdSlice = [cmdSlice[0], ...cmdSlice.slice(3)];
      }
      const pipeIdx = cmdSlice.findIndex((w) => w.raw === "|");
      const args: Array<{ text: string; dim: boolean }> = [];
      const pushArg = (text: string, dim: boolean) => {
        const prev = args[args.length - 1];
        if (prev && prev.dim === dim) {
          prev.text += ` ${text}`;
        } else {
          args.push({ text: args.length > 0 ? ` ${text}` : text, dim });
        }
      };

      cmdSlice.slice(1).forEach((w, idx) => {
        const pos = idx + 1;
        const dim =
          (pipeIdx >= 0 && pos >= pipeIdx) ||
          isFlag(w.raw) ||
          /^<<-?/.test(w.raw) ||
          /^\d?[<>]/.test(w.raw);
        const rawText = w.raw.includes("\n")
          ? `${w.raw.slice(0, w.raw.indexOf("\n"))}…`
          : shortenPathArg(w.raw);
        pushArg(rawText, dim);
      });

      return {
        envPrefix,
        prog: prog || (cmdSlice[0]?.raw ?? ""),
        args,
      };
    });

    const testChip = detectTestResultChip(output, allLines, exitCode);
    if (testChip) addChip(testChip);

    let title: string;
    if (segs.length === 1 && segs[0]) {
      title = summarizeSingleSegment(segs[0]);
    } else {
      const families = new Set(segs.map((s) => classifyFamily(s.prog)));
      const progs = new Set(segs.map((s) => s.prog));
      if (families.size === 1) {
        const fam = [...families][0] ?? "other";
        const groupLabel = progs.size === 1 ? ([...progs][0] ?? FAMILY_GROUP_NAME[fam]) : FAMILY_GROUP_NAME[fam];
        title = `${groupLabel} · ${segs.length} commands`;
      } else {
        title = `shell · ${segs.length} commands`;
      }
    }

    const firstSeg = segs[0];
    const firstQuery = firstSeg
      ? extractInspectQuery(
          firstSeg.prog,
          firstSeg.cmdWords.slice(1).map((w) => w.value),
        )
      : null;

    return {
      parsed: true,
      title,
      context,
      scriptLines: allLines.slice(0, 6),
      moreScriptCount: Math.max(0, allLines.length - 6),
      firstProg: firstSeg?.prog ?? "",
      firstQuery,
    };
  } catch {
    return fallback;
  }
}

const CATEGORY_VERBS: Readonly<Record<ToolCallCategory, string>> = {
  read: "READ",
  write: "WRITE",
  edit: "EDIT",
  bash: "BASH",
  web: "WEB",
  search: "SEARCH",
  subagent: "AGENT",
  plan: "PLAN",
  other: "TOOL",
};

export interface PlanToolStep {
  readonly title: string;
  readonly status: "done" | "in_progress" | "pending" | "blocked" | "skipped";
}

function normalizePlanStepStatus(raw: unknown): PlanToolStep["status"] {
  const s = typeof raw === "string" ? raw.trim().toLowerCase() : "";
  if (s === "done" || s === "completed") return "done";
  if (s === "in_progress" || s === "running" || s === "active") return "in_progress";
  if (s === "blocked" || s === "failed" || s === "error") return "blocked";
  if (s === "skipped" || s === "cancelled" || s === "canceled") return "skipped";
  return "pending";
}

export function parsePlanToolSteps(rawArguments: string | undefined): readonly PlanToolStep[] | null {
  if (!rawArguments) return null;
  try {
    const parsed: unknown = JSON.parse(rawArguments);
    if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) return null;
    const record = parsed as Record<string, unknown>;
    const rawList = Array.isArray(record.steps)
      ? record.steps
      : Array.isArray(record.plan)
        ? record.plan
        : Array.isArray(record.todos)
          ? record.todos
          : null;
    if (!rawList || rawList.length === 0) return null;
    const steps: PlanToolStep[] = [];
    for (const item of rawList) {
      if (!item || typeof item !== "object" || Array.isArray(item)) continue;
      const obj = item as Record<string, unknown>;
      const titleRaw = obj.title ?? obj.step ?? obj.text ?? obj.content;
      if (typeof titleRaw !== "string" || !titleRaw.trim()) continue;
      steps.push({
        title: titleRaw.trim(),
        status: normalizePlanStepStatus(obj.status),
      });
    }
    return steps.length > 0 ? steps : null;
  } catch {
    return null;
  }
}

export interface ToolEditDiffPreview {
  readonly filePath: string;
  readonly patch: string;
  readonly additions: number;
  readonly deletions: number;
}

function countPatchDeltas(patch: string): { additions: number; deletions: number } {
  let additions = 0;
  let deletions = 0;
  for (const line of patch.split(/\r?\n/)) {
    if (line.startsWith("+") && !line.startsWith("+++ ")) additions += 1;
    else if (line.startsWith("-") && !line.startsWith("--- ")) deletions += 1;
  }
  return { additions, deletions };
}

function buildSyntheticPatchFromPairs(
  pairs: ReadonlyArray<{ readonly oldText: string; readonly newText: string }>,
): string | null {
  const hunks: string[] = [];
  for (const pair of pairs) {
    const oldLines = pair.oldText ? pair.oldText.replace(/\r\n/g, "\n").split("\n") : [];
    const newLines = pair.newText ? pair.newText.replace(/\r\n/g, "\n").split("\n") : [];
    if (oldLines.length === 0 && newLines.length === 0) continue;
    let prefix = 0;
    while (
      prefix < oldLines.length &&
      prefix < newLines.length &&
      oldLines[prefix] === newLines[prefix]
    ) {
      prefix += 1;
    }
    let suffix = 0;
    while (
      suffix < oldLines.length - prefix &&
      suffix < newLines.length - prefix &&
      oldLines[oldLines.length - 1 - suffix] === newLines[newLines.length - 1 - suffix]
    ) {
      suffix += 1;
    }
    const ctxStart = Math.max(0, prefix - 2);
    const ctxEndOld = Math.min(oldLines.length, oldLines.length - suffix + 2);
    const ctxEndNew = Math.min(newLines.length, newLines.length - suffix + 2);
    const body: string[] = [];
    for (let i = ctxStart; i < prefix; i++) body.push(` ${oldLines[i]}`);
    for (let i = prefix; i < oldLines.length - suffix; i++) body.push(`-${oldLines[i]}`);
    for (let i = prefix; i < newLines.length - suffix; i++) body.push(`+${newLines[i]}`);
    for (let i = oldLines.length - suffix; i < ctxEndOld; i++) body.push(` ${oldLines[i]}`);
    if (body.length === 0) continue;
    const oldCount = ctxEndOld - ctxStart;
    const newCount = ctxEndNew - ctxStart;
    hunks.push(`@@ -${ctxStart + 1},${oldCount} +${ctxStart + 1},${newCount} @@\n${body.join("\n")}`);
  }
  return hunks.length > 0 ? hunks.join("\n") : null;
}

export function extractToolEditDiff(tool: XRayToolCall): ToolEditDiffPreview | null {
  if (tool.category !== "edit" && tool.category !== "write") return null;
  const filePath = parseCleanPath(resolveToolRawInput(tool)).name || tool.name;

  // 1. Prefer unified diff already emitted by the driver in output.
  if (tool.output) {
    const trimmedOut = tool.output.trim();
    if (/^@@ -\d+(?:,\d+)? \+\d+(?:,\d+)? @@/m.test(trimmedOut)) {
      const { additions, deletions } = countPatchDeltas(trimmedOut);
      if (additions > 0 || deletions > 0) {
        return { filePath, patch: trimmedOut, additions, deletions };
      }
    }
  }

  // 2. Fallback to structured replacement pairs in rawArguments (handles historical sessions
  //    whose agy output was a truncated JSON array of full-file oldText/newText).
  if (tool.rawArguments) {
    try {
      const parsed: unknown = JSON.parse(tool.rawArguments);
      if (parsed && typeof parsed === "object" && !Array.isArray(parsed)) {
        const rec = parsed as Record<string, unknown>;
        const pairs: Array<{ oldText: string; newText: string }> = [];
        const rawEdits = Array.isArray(rec.Edits)
          ? rec.Edits
          : Array.isArray(rec.edits)
            ? rec.edits
            : null;
        if (rawEdits) {
          for (const item of rawEdits) {
            if (!item || typeof item !== "object" || Array.isArray(item)) continue;
            const e = item as Record<string, unknown>;
            const oldText =
              typeof e.Target === "string"
                ? e.Target
                : typeof e.old_string === "string"
                  ? e.old_string
                  : typeof e.oldText === "string"
                    ? e.oldText
                    : null;
            const newText =
              typeof e.Replacement === "string"
                ? e.Replacement
                : typeof e.new_string === "string"
                  ? e.new_string
                  : typeof e.newText === "string"
                    ? e.newText
                    : null;
            if (oldText !== null && newText !== null) {
              pairs.push({ oldText, newText });
            }
          }
        } else {
          const oldText =
            typeof rec.Target === "string"
              ? rec.Target
              : typeof rec.old_string === "string"
                ? rec.old_string
                : typeof rec.oldText === "string"
                  ? rec.oldText
                  : typeof rec.TargetContent === "string"
                    ? rec.TargetContent
                    : null;
          const newText =
            typeof rec.Replacement === "string"
              ? rec.Replacement
              : typeof rec.new_string === "string"
                ? rec.new_string
                : typeof rec.newText === "string"
                  ? rec.newText
                  : typeof rec.ReplacementContent === "string"
                    ? rec.ReplacementContent
                    : null;
          if (oldText !== null && newText !== null) {
            pairs.push({ oldText, newText });
          }
        }
        const patch = buildSyntheticPatchFromPairs(pairs);
        if (patch) {
          const { additions, deletions } = countPatchDeltas(patch);
          return { filePath, patch, additions, deletions };
        }
      }
    } catch {
      // Ignore unparseable rawArguments.
    }
  }
  return null;
}

function extractRawArgField(rawArguments: string | undefined, keys: readonly string[]): string | null {
  if (!rawArguments) return null;
  try {
    const parsed: unknown = JSON.parse(rawArguments);
    if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) return null;
    const record = parsed as Record<string, unknown>;
    // Prefer Codex `actions[0].command` when available because it already contains
    // the unwrapped inner script without outer `zsh -lc "..."` quoting.
    if (Array.isArray(record.actions) && record.actions.length > 0) {
      const firstAction = record.actions[0];
      if (firstAction && typeof firstAction === "object" && !Array.isArray(firstAction)) {
        const actionCmd = (firstAction as Record<string, unknown>).command;
        if (typeof actionCmd === "string" && actionCmd.trim()) {
          return actionCmd.trim();
        }
      }
    }
    for (const key of keys) {
      const val = record[key];
      if (typeof val === "string" && val.trim()) return val.trim();
      if (Array.isArray(val) && val.length > 0 && val.every((x) => typeof x === "string")) {
        const arr = val as string[];
        // Handle argv shell wrapper arrays like ["/bin/zsh", "-lc", "export ...; git status"]
        if (
          arr.length >= 3 &&
          /^(?:\/[^\s]+\/)?(?:ba|z|da|k|a)?sh$/.test(arr[0] ?? "") &&
          /^-[A-Za-z]*c[A-Za-z]*$/.test(arr[1] ?? "") &&
          (arr[2] ?? "").trim()
        ) {
          return arr[2]!.trim();
        }
        const joined = arr.join(" ").trim();
        if (joined) return joined;
      }
    }
  } catch {
    return null;
  }
  return null;
}

export function formatToolOutputText(raw: string | undefined): string | null {
  if (!raw) return null;
  const trimmed = raw.trim();
  if (!trimmed) return null;
  // Suppress raw ACP diff JSON dumps in primary preview regardless of key ordering
  // or output truncation (technical details still retain the full raw payload).
  if (trimmed.startsWith("[")) {
    let parsedArray = false;
    if (trimmed.endsWith("]")) {
      try {
        const parsed: unknown = JSON.parse(trimmed);
        parsedArray = true;
        if (
          Array.isArray(parsed) &&
          parsed.length > 0 &&
          parsed.every(
            (item) =>
              item !== null &&
              typeof item === "object" &&
              !Array.isArray(item) &&
              (item as Record<string, unknown>).type === "diff",
          )
        ) {
          return null;
        }
      } catch {
        // Fall through to truncated-array heuristic below.
      }
    }
    if (
      !parsedArray &&
      /^\[\s*\{/.test(trimmed) &&
      /"type"\s*:\s*"diff"/.test(trimmed) &&
      (/"(?:oldText|newText)"\s*:/.test(trimmed) || /^\[\s*\{\s*"type"\s*:\s*"diff"/.test(trimmed))
    ) {
      return null;
    }
  }
  if (trimmed.startsWith("{") && trimmed.endsWith("}")) {
    try {
      const parsed: unknown = JSON.parse(trimmed);
      if (parsed && typeof parsed === "object" && !Array.isArray(parsed)) {
        const record = parsed as Record<string, unknown>;
        if (Array.isArray(record.content)) {
          const textParts: string[] = [];
          for (const item of record.content) {
            if (
              item &&
              typeof item === "object" &&
              !Array.isArray(item) &&
              typeof (item as Record<string, unknown>).text === "string"
            ) {
              const part = (item as Record<string, unknown>).text as string;
              if (part.length > 0) textParts.push(part);
            }
          }
          if (textParts.length > 0) {
            return textParts.join("\n");
          }
          if (record.content.length === 0) {
            return null;
          }
        }
      }
    } catch {
      // Not valid JSON; render raw output as-is.
    }
  }
  return raw;
}

function isGenericToolSummary(summary: string, tool: XRayToolCall): boolean {
  const lower = summary.toLowerCase();
  if (lower === tool.name.toLowerCase()) return true;
  if (tool.category === "bash" && (lower === "bash" || lower === "bash script" || lower === "shell" || lower === "sh")) {
    return true;
  }
  return false;
}

function resolveToolRawInput(tool: XRayToolCall): string {
  const summary = tool.summary?.trim() || undefined;
  if (tool.category === "bash") {
    const fromArgs = extractRawArgField(tool.rawArguments, [
      "command",
      "cmd",
      "CommandLine",
      "script",
      "argv",
    ]);
    if (fromArgs) return fromArgs;
    if (summary && !isGenericToolSummary(summary, tool)) return summary;
    return summary ?? tool.name;
  }
  if (summary && !isGenericToolSummary(summary, tool)) return summary;
  if (tool.category === "read" || tool.category === "edit" || tool.category === "write") {
    return (
      extractRawArgField(tool.rawArguments, ["path", "file_path", "filePath", "Path", "TargetFile"]) ??
      summary ??
      tool.name
    );
  }
  if (tool.category === "search") {
    return (
      extractRawArgField(tool.rawArguments, ["query", "Query", "pattern", "Pattern"]) ??
      summary ??
      tool.name
    );
  }
  return summary ?? tool.name;
}

function parseSchedule(tool: XRayToolCall) {
  if (tool.category !== "other" || tool.name.toLowerCase() !== "schedule" || !tool.rawArguments) {
    return null;
  }
  try {
    const args: unknown = JSON.parse(tool.rawArguments);
    if (!args || typeof args !== "object" || !("DurationSeconds" in args)) return null;
    const seconds = args.DurationSeconds;
    if (typeof seconds !== "number" || !Number.isSafeInteger(seconds) || seconds < 0) return null;
    const prompt = "Prompt" in args && typeof args.Prompt === "string" ? args.Prompt.trim() : "";
    return { delay: `${seconds} сек`, prompt };
  } catch {
    return null;
  }
}

const SHELL_BOILERPLATE_PROGS = new Set(["export", "unset", "set", "shopt", "setopt"]);
const SKILL_MD_HINT_RE = /skill\.md/i;
const SKILL_PATH_RE = /(?:^|\/)skills\/(?:[^/]+\/)*([^/]+)\/SKILL\.md(?::\d+(?:-\d+)?)?$/i;
const SHELL_READ_VALUE_FLAGS: Readonly<Record<string, ReadonlySet<string>>> = {
  head: new Set(["-n", "-c", "--lines", "--bytes"]),
  tail: new Set(["-n", "-c", "--lines", "--bytes"]),
  sed: new Set(["-e", "-f", "--expression", "--file"]),
  nl: new Set(["-b", "-d", "-f", "-h", "-i", "-l", "-n", "-s", "-v", "-w"]),
  bat: new Set([
    "-l",
    "--language",
    "-r",
    "--line-range",
    "--style",
    "--theme",
    "--color",
    "--paging",
    "--tabs",
    "--wrap",
    "--file-name",
  ]),
};
const DISPLAY_CATEGORY_CACHE_MAX = 4096;
const DISPLAY_CATEGORY_MAX_KEY_LEN = 4096;
const displayCategoryByTool = new WeakMap<XRayToolCall, ToolDisplayCategory>();
const skillReadByTool = new WeakMap<XRayToolCall, SkillReadInfo | null>();
const bashDisplayCategoryByKey = new Map<string, ToolCallCategory>();

function resolveRelativePath(baseDir: string | undefined, target: string): string {
  const cleanTarget = target.trim().replace(/^["'`]+|["'`]+$/g, "");
  if (!baseDir || !cleanTarget) return cleanTarget;
  if (
    cleanTarget.startsWith("/") ||
    cleanTarget.startsWith("~") ||
    cleanTarget.startsWith("$HOME") ||
    /^[A-Za-z]:[\\/]/.test(cleanTarget)
  ) {
    return cleanTarget;
  }
  const cleanBase = baseDir.trim().replace(/^["'`]+|["'`]+$/g, "").replace(/\/+$/, "");
  if (!cleanBase) return cleanTarget;
  return `${cleanBase}/${cleanTarget.replace(/^\.\//, "")}`;
}

export function parseSkillPath(rawPath: string): SkillReadInfo | null {
  if (!rawPath || !SKILL_MD_HINT_RE.test(rawPath)) return null;
  const safe = collapseWs(redactSecretsInSummary(rawPath));
  let cleaned = safe.replace(FILE_PREFIX_RE, "").trim();
  cleaned = cleaned.replace(/^["'`]+|["'`]+$/g, "").trim().replace(/\\/g, "/");
  if (
    SHELL_WRAPPER_RE.test(cleaned) ||
    /[\n|;&`<>"]/.test(cleaned) ||
    /'[^']*'/.test(cleaned)
  ) {
    return null;
  }
  const match = SKILL_PATH_RE.exec(cleaned);
  if (!match) return null;
  const name = match[1]?.trim() ?? "";
  if (!name || name === "." || name === "..") return null;
  const displayPath = cleaned
    .replace(/^(?:\.\.\/)+/, "")
    .replace(/^\/?(?:Users|home)\/[^/]+(?=\/|$)/, "~")
    .replace(/^\/?root(?=\/|$)/, "~");
  return {
    name,
    rawPath: cleaned,
    displayPath,
  };
}

function parseRawArgsObject(rawArguments: string | undefined): Record<string, unknown> | null {
  if (!rawArguments) return null;
  const trimmed = rawArguments.trim();
  if (!trimmed.startsWith("{")) return null;
  try {
    const parsed: unknown = JSON.parse(trimmed);
    if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) return null;
    return parsed as Record<string, unknown>;
  } catch {
    return null;
  }
}

function extractObjectStringOrArgv(
  rec: Record<string, unknown> | null,
  keys: readonly string[],
): string | null {
  if (!rec) return null;
  for (const key of keys) {
    const val = rec[key];
    if (typeof val === "string" && val.trim()) return val.trim();
    if (Array.isArray(val) && val.length > 0 && val.every((x) => typeof x === "string")) {
      const arr = val as string[];
      if (
        arr.length >= 3 &&
        /^(?:\/[^\s]+\/)?(?:ba|z|da|k|a)?sh$/.test(arr[0] ?? "") &&
        /^-[A-Za-z]*c[A-Za-z]*$/.test(arr[1] ?? "") &&
        (arr[2] ?? "").trim()
      ) {
        return arr[2]!.trim();
      }
      const joined = arr.join(" ").trim();
      if (joined) return joined;
    }
  }
  return null;
}

const SHELL_TOOL_NAMES = new Set(["bash", "shell", "sh", "run_command"]);

function extractShellSkillReadPath(rawCommand: string, cwd?: string): string | null {
  if (!rawCommand || !SKILL_MD_HINT_RE.test(rawCommand)) return null;
  const unwrapped = unwrapShellCommand(rawCommand);
  try {
    const rawSegs = splitShellSegments(unwrapped);
    let cdDir: string | null = null;
    let targetSeg: AnalyzedSegment | null = null;

    for (const rawSeg of rawSegs) {
      const seg = analyzeSegment(rawSeg);
      if (seg.words.length === 0 || isEchoSeparator(seg)) continue;
      if (UNEXPECTED_LEADING.has(seg.words[seg.progAt]?.raw ?? "")) return null;
      if (seg.compound || seg.heredoc) return null;
      if (SHELL_BOILERPLATE_PROGS.has(seg.prog) && targetSeg === null) continue;
      if (isSimpleCdSegment(seg)) {
        const dir = seg.cmdWords[1]?.value ?? null;
        if (targetSeg === null) {
          cdDir = dir ? resolveRelativePath(cdDir ?? cwd, dir) : cdDir;
          continue;
        }
        if (cdDir !== null && dir && resolveRelativePath(cwd, dir) === cdDir) continue;
        return null;
      }
      if (targetSeg !== null) return null;
      targetSeg = seg;
    }

    if (!targetSeg || !SHELL_READ_PROGS.has(targetSeg.prog)) return null;

    const restAfterCmd = targetSeg.words.slice(targetSeg.progAt);
    for (let i = 0; i < restAfterCmd.length; i += 1) {
      const w = restAfterCmd[i]!;
      if (w.raw === "|") {
        const nextProg = progBase(restAfterCmd[i + 1]?.value ?? "");
        if (!SHELL_READ_PROGS.has(nextProg)) return null;
      } else if (/^\d?>/.test(w.raw)) {
        return null;
      }
    }

    const prog = targetSeg.prog;
    const valueFlags = SHELL_READ_VALUE_FLAGS[prog];
    const positional: string[] = [];
    let sedHasExplicitExpr = false;
    let afterDoubleDash = false;

    for (let i = 1; i < targetSeg.cmdWords.length; i += 1) {
      const word = targetSeg.cmdWords[i]!;
      const val = word.value;
      if (!afterDoubleDash && val === "--") {
        afterDoubleDash = true;
        continue;
      }
      if (!afterDoubleDash && (isFlag(val) || /^-\d+$/.test(val))) {
        if (prog === "sed") {
          if (
            /^-[A-Za-z]*i/.test(val) ||
            val === "--in-place" ||
            val.startsWith("--in-place=")
          ) {
            return null;
          }
          if (val === "-e" || val === "-f" || val === "--expression" || val === "--file") {
            sedHasExplicitExpr = true;
          } else if (
            val.startsWith("-e") ||
            val.startsWith("-f") ||
            val.startsWith("--expression=") ||
            val.startsWith("--file=")
          ) {
            sedHasExplicitExpr = true;
            continue;
          }
        }
        if (valueFlags?.has(val)) {
          i += 1;
        }
        continue;
      }
      positional.push(val);
    }

    const files =
      prog === "sed" && !sedHasExplicitExpr && positional.length >= 2
        ? positional.slice(1)
        : positional;

    if (files.length !== 1) return null;
    return resolveRelativePath(cdDir ?? cwd, files[0]!);
  } catch {
    return null;
  }
}

export function extractSkillRead(tool: XRayToolCall): SkillReadInfo | null {
  if (tool.category !== "read" && tool.category !== "bash") return null;
  const cached = skillReadByTool.get(tool);
  if (cached !== undefined) return cached;

  const hasHint =
    (tool.summary !== undefined && SKILL_MD_HINT_RE.test(tool.summary)) ||
    (tool.rawArguments !== undefined && SKILL_MD_HINT_RE.test(tool.rawArguments));
  if (!hasHint) {
    skillReadByTool.set(tool, null);
    return null;
  }

  let result: SkillReadInfo | null = null;
  const rec = parseRawArgsObject(tool.rawArguments);
  const effectiveCwd =
    rec && typeof rec.cwd === "string" && rec.cwd.trim() ? rec.cwd.trim() : tool.cwd;

  // Codex commandExecution payloads include structured `actions`. A command with
  // multiple actions or a non-read action (e.g. `listFiles`) is never a single skill read.
  if (rec && Array.isArray(rec.actions) && rec.actions.length > 0) {
    if (rec.actions.length === 1) {
      const action = rec.actions[0];
      if (action && typeof action === "object" && !Array.isArray(action)) {
        const actionRec = action as Record<string, unknown>;
        if (actionRec.type === "read") {
          if (typeof actionRec.path === "string" && actionRec.path.trim()) {
            result = parseSkillPath(resolveRelativePath(effectiveCwd, actionRec.path.trim()));
          } else if (typeof actionRec.command === "string" && actionRec.command.trim()) {
            const shellPath = extractShellSkillReadPath(actionRec.command.trim(), effectiveCwd);
            if (shellPath) result = parseSkillPath(shellPath);
          }
        }
      }
    }
    skillReadByTool.set(tool, result);
    return result;
  }

  if (tool.category === "bash" || SHELL_TOOL_NAMES.has(tool.name.toLowerCase())) {
    const cmd =
      extractObjectStringOrArgv(rec, ["command", "cmd", "CommandLine", "script", "argv"]) ??
      (tool.summary?.trim() || null);
    if (cmd) {
      const shellPath = extractShellSkillReadPath(cmd, effectiveCwd);
      if (shellPath) {
        result = parseSkillPath(shellPath);
      }
    }
  } else {
    const argPath = extractObjectStringOrArgv(rec, [
      "path",
      "file_path",
      "filePath",
      "Path",
      "TargetFile",
    ]);
    if (argPath) {
      result =
        parseSkillPath(argPath) ??
        parseSkillPath(resolveRelativePath(effectiveCwd, argPath));
    }
    if (!result && tool.summary) {
      const strippedSummary = tool.summary
        .trim()
        .replace(FILE_PREFIX_RE, "")
        .trim()
        .replace(/^["'`]+|["'`]+$/g, "")
        .trim();
      result =
        parseSkillPath(strippedSummary) ??
        parseSkillPath(resolveRelativePath(effectiveCwd, strippedSummary));
    }
  }

  skillReadByTool.set(tool, result);
  return result;
}

function isSimpleCdSegment(seg: AnalyzedSegment): boolean {
  return (
    seg.prog === "cd" &&
    seg.cmdWords.length === 2 &&
    seg.env.length === 0 &&
    seg.words.length === 2
  );
}

function resolveShellDisplayCategory(rawCommand: string): ToolCallCategory {
  const unwrapped = unwrapShellCommand(rawCommand);
  try {
    const rawSegs = splitShellSegments(unwrapped);
    let candidate: AnalyzedSegment | null = null;
    let cdDir: string | null = null;
    for (let i = 0; i < rawSegs.length; i += 1) {
      const seg = analyzeSegment(rawSegs[i]!);
      if (seg.words.length === 0 || isEchoSeparator(seg)) continue;
      if (UNEXPECTED_LEADING.has(seg.words[seg.progAt]?.raw ?? "")) {
        return "bash";
      }
      if (cdDir !== null && isSimpleCdSegment(seg) && (seg.cmdWords[1]?.value ?? null) === cdDir) {
        continue;
      }
      if (candidate === null) {
        candidate = seg;
        continue;
      }
      // Drop leading shell setup boilerplate (`export`, `unset`, `set`, `shopt`, `setopt`)
      // and leading `cd <dir>` (plus identical repeats) whenever a substantive command follows.
      if (SHELL_BOILERPLATE_PROGS.has(candidate.prog)) {
        candidate = seg;
        continue;
      }
      if (cdDir === null && isSimpleCdSegment(candidate)) {
        cdDir = candidate.cmdWords[1]?.value ?? null;
        if (cdDir !== null && isSimpleCdSegment(seg) && (seg.cmdWords[1]?.value ?? null) === cdDir) {
          candidate = null;
          continue;
        }
        candidate = seg;
        continue;
      }
      // Once the first substantive command is known and is not a read/search
      // program, remaining segments cannot change the display category.
      if (!SHELL_SEARCH_PROGS.has(candidate.prog) && !SHELL_READ_PROGS.has(candidate.prog)) {
        return "bash";
      }
    }
    if (!candidate) return "bash";
    if (SHELL_SEARCH_PROGS.has(candidate.prog)) return "search";
    if (SHELL_READ_PROGS.has(candidate.prog)) return "read";
    return "bash";
  } catch {
    return "bash";
  }
}

export function resolveToolDisplayCategory(tool: XRayToolCall): ToolDisplayCategory {
  const cached = displayCategoryByTool.get(tool);
  if (cached !== undefined) return cached;

  let result: ToolDisplayCategory;
  if (parseSchedule(tool)) {
    result = "wait";
  } else if (extractSkillRead(tool)) {
    result = "skill";
  } else if (tool.category !== "bash") {
    result = tool.category;
  } else {
    const rawCmd = resolveToolRawInput(tool);
    const cacheable = rawCmd.length <= DISPLAY_CATEGORY_MAX_KEY_LEN;
    const byKey = cacheable ? bashDisplayCategoryByKey.get(rawCmd) : undefined;
    if (byKey !== undefined) {
      result = byKey;
    } else {
      // Collapsed groups only need the first program name, never secret-redacted
      // full script rendering or stdout test summaries.
      result = resolveShellDisplayCategory(rawCmd);
      if (cacheable) {
        if (bashDisplayCategoryByKey.size >= DISPLAY_CATEGORY_CACHE_MAX) {
          const oldest = bashDisplayCategoryByKey.keys().next().value;
          if (oldest !== undefined) bashDisplayCategoryByKey.delete(oldest);
        }
        bashDisplayCategoryByKey.set(rawCmd, result);
      }
    }
  }

  displayCategoryByTool.set(tool, result);
  return result;
}

/**
 * Projects a single tool call into its calm station-row representation:
 * verb, clean parsed subject segments, quiet context chips, and optional script lines.
 */
export interface SubagentDescriptor {
  readonly role: string;
  readonly task: string | null;
}

const GENERIC_SUBAGENT_NAMES = new Set([
  "invoke_subagent",
  "run invoke_subagent",
  "subagent",
  "agent",
  "task",
  "spawn_agent",
]);

export function extractSubagentDescriptor(
  tool: XRayToolCall,
  childStreamTitle?: string | null,
): SubagentDescriptor {
  const fromStream = childStreamTitle?.trim();
  const fromRole = extractRawArgField(tool.rawArguments, [
    "Role",
    "role",
    "title",
    "Title",
    "description",
    "Description",
    "TypeName",
    "typeName",
    "subagent_type",
  ]);
  const summaryClean = tool.summary?.trim();
  const validSummary =
    summaryClean && !GENERIC_SUBAGENT_NAMES.has(summaryClean.toLowerCase())
      ? summaryClean
      : null;

  const role =
    (fromStream && !GENERIC_SUBAGENT_NAMES.has(fromStream.toLowerCase()) ? fromStream : null) ??
    (fromRole && !GENERIC_SUBAGENT_NAMES.has(fromRole.toLowerCase()) ? fromRole : null) ??
    validSummary ??
    "Субагент";

  const rawPrompt = extractRawArgField(tool.rawArguments, [
    "Prompt",
    "prompt",
    "brief",
    "task",
    "Task",
    "Description",
    "description",
  ]);
  let task: string | null = null;
  if (rawPrompt) {
    const firstLine = rawPrompt
      .split(/\r?\n/)
      .map((l) => l.trim().replace(/^[#>*•-]+\s*/, ""))
      .find((l) => l.length > 0);
    if (firstLine && firstLine.toLowerCase() !== role.toLowerCase()) {
      task = collapseWs(redactSecretsInSummary(firstLine));
    }
  }
  return { role: collapseWs(redactSecretsInSummary(role)), task };
}

export interface DefineSubagentSpec {
  readonly name: string;
  readonly description: string | null;
  readonly systemPrompt: string | null;
  readonly capabilities: readonly string[];
}

export function parseDefineSubagentArgs(
  rawArguments?: string,
): DefineSubagentSpec | null {
  if (!rawArguments) return null;
  const trimmed = rawArguments.trim();
  if (!trimmed.startsWith("{")) return null;
  try {
    const parsed: unknown = JSON.parse(trimmed);
    if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) {
      return null;
    }
    const rec = parsed as Record<string, unknown>;
    const rawName =
      (typeof rec.Name === "string" && rec.Name.trim()) ||
      (typeof rec.name === "string" && rec.name.trim()) ||
      "";
    const rawDesc =
      (typeof rec.Description === "string" && rec.Description.trim()) ||
      (typeof rec.description === "string" && rec.description.trim()) ||
      "";
    const rawPrompt =
      (typeof rec.SystemPrompt === "string" && rec.SystemPrompt.trim()) ||
      (typeof rec.systemPrompt === "string" && rec.systemPrompt.trim()) ||
      (typeof rec.system_prompt === "string" && rec.system_prompt.trim()) ||
      "";
    if (!rawName && !rawDesc && !rawPrompt) return null;

    const capabilities: string[] = [];
    if (rec.EnableWriteTools === true || rec.enableWriteTools === true) {
      capabilities.push("write");
    }
    if (rec.EnableMCPTools === true || rec.enableMCPTools === true) {
      capabilities.push("mcp");
    }
    if (rec.EnableSubagentTools === true || rec.enableSubagentTools === true) {
      capabilities.push("subagents");
    }

    return {
      name: collapseWs(redactSecretsInSummary(rawName || "subagent")),
      description: rawDesc
        ? collapseWs(redactSecretsInSummary(rawDesc))
        : null,
      systemPrompt: rawPrompt ? redactSecretsInSummary(rawPrompt) : null,
      capabilities,
    };
  } catch {
    return null;
  }
}

function extractCollabReceiverCount(tool: XRayToolCall): number {
  const ids = new Set<string>();
  if (tool.childOutcomes) {
    for (const outcome of tool.childOutcomes) {
      if (outcome.childStreamId) ids.add(outcome.childStreamId);
    }
  }
  if (tool.rawArguments) {
    const trimmed = tool.rawArguments.trim();
    if (trimmed.startsWith("{")) {
      try {
        const parsed: unknown = JSON.parse(trimmed);
        if (parsed && typeof parsed === "object" && !Array.isArray(parsed)) {
          const rec = parsed as Record<string, unknown>;
          const list = rec.receiverThreadIds ?? rec.receiver_thread_ids;
          if (Array.isArray(list)) {
            for (const item of list) {
              if (typeof item === "string" && item.trim()) {
                ids.add(item.trim());
              }
            }
          }
        }
      } catch {
        // Ignore non-JSON rawArguments.
      }
    }
  }
  if (ids.size === 0 && tool.childStreamId) {
    ids.add(tool.childStreamId);
  }
  return ids.size;
}

function formatRussianAwaitedSubagents(count: number): string {
  if (count <= 0) return "субагентов";
  if (count === 1) return "субагента";
  const mod100 = count % 100;
  const mod10 = mod100 % 10;
  if (mod10 === 1 && mod100 !== 11) return `${count} субагента`;
  return `${count} субагентов`;
}

export function formatToolStation(
  tool: XRayToolCall,
  childStreamTitle?: string | null,
): ToolStationView {
  const rawInput = resolveToolRawInput(tool);
  const safeSummary = formatToolSummary({ ...tool, summary: rawInput });
  const chips: StationChip[] = [];
  const seen = new Set<string>();
  const addChip = (chip: StationChip) => {
    if (!seen.has(chip.text)) {
      seen.add(chip.text);
      chips.push(chip);
    }
  };

  let verb = CATEGORY_VERBS[tool.category];
  let subjectParts: readonly SubjectSegment[] = [{ text: safeSummary, tone: "bright" }];
  let scriptLines: readonly ParsedScriptLine[] = [];
  let moreScriptCount = 0;
  const collabAction = classifySubagentControlTool(tool);
  const schedule = parseSchedule(tool);
  const skillRead = extractSkillRead(tool);

  if (schedule) {
    verb = "WAIT";
    subjectParts = [{ text: schedule.delay, tone: "bright" }];
  } else if (skillRead) {
    verb = "SKILL";
    subjectParts = [{ text: skillRead.name, tone: "bright" }];
    if (tool.category === "bash") {
      const parsed = parseShellCommand(rawInput, tool.output, tool.exitCode);
      for (const c of parsed.context) addChip(c);
      scriptLines = parsed.scriptLines;
      moreScriptCount = parsed.moreScriptCount;
    }
  } else if (tool.category === "bash") {
    const parsed = parseShellCommand(rawInput, tool.output, tool.exitCode);
    if (parsed.parsed) {
      if (SHELL_SEARCH_PROGS.has(parsed.firstProg)) {
        verb = "SEARCH";
      } else if (SHELL_READ_PROGS.has(parsed.firstProg)) {
        verb = "READ";
      }
    }
    subjectParts = [{ text: parsed.title, tone: "bright" }];
    for (const c of parsed.context) addChip(c);
    scriptLines = parsed.scriptLines;
    moreScriptCount = parsed.moreScriptCount;
  } else if (
    tool.category === "read" ||
    tool.category === "edit" ||
    tool.category === "write"
  ) {
    const clean = parseCleanPath(rawInput);
    subjectParts = clean.parts;
  } else if (tool.category === "search") {
    const cleaned = safeSummary.replace(/^(?:Search|Grep|Find)\s+/i, "").trim();
    subjectParts = [{ text: cleaned || safeSummary, tone: "bright" }];
  } else if (collabAction === "wait") {
    verb = "WAIT";
    const receiverCount = extractCollabReceiverCount(tool);
    const targetTitle = childStreamTitle?.trim();
    if (targetTitle && receiverCount <= 1) {
      subjectParts = [{ text: `Ожидание ${targetTitle}`, tone: "bright" }];
    } else {
      subjectParts = [
        { text: `Ожидание ${formatRussianAwaitedSubagents(receiverCount)}`, tone: "bright" },
      ];
    }
  } else if (collabAction !== null) {
    verb = "AGENT";
    const targetTitle = childStreamTitle?.trim();
    const label =
      collabAction === "close"
        ? targetTitle ? `Остановка ${targetTitle}` : "Остановка субагента"
        : collabAction === "send"
          ? targetTitle ? `Сообщение ${targetTitle}` : "Сообщение субагенту"
          : targetTitle ? `Возобновление ${targetTitle}` : "Возобновление субагента";
    const task = collabAction === "send" ? extractSubagentDescriptor(tool, childStreamTitle).task : null;
    subjectParts = task
      ? [
          { text: label, tone: "bright" },
          { text: ` · ${truncateText(task, 72)}`, tone: "dim" },
        ]
      : [{ text: label, tone: "bright" }];
  } else if (tool.category === "subagent") {
    const sub = extractSubagentDescriptor(tool, childStreamTitle);
    subjectParts = sub.task
      ? [
          { text: sub.role, tone: "bright" },
          { text: ` · ${truncateText(sub.task, 72)}`, tone: "dim" },
        ]
      : [{ text: sub.role, tone: "bright" }];
  } else if (tool.name.toLowerCase() === "define_subagent") {
    const spec = parseDefineSubagentArgs(tool.rawArguments);
    if (spec) {
      verb = "AGENT";
      subjectParts = spec.description
        ? [
            { text: spec.name, tone: "bright" },
            { text: ` · ${truncateText(spec.description, 72)}`, tone: "dim" },
          ]
        : [{ text: spec.name, tone: "bright" }];
      for (const cap of spec.capabilities) {
        addChip({ text: cap, tone: "plain" });
      }
    }
  } else if (tool.category === "plan") {
    const steps = parsePlanToolSteps(tool.rawArguments);
    if (steps && steps.length > 0) {
      const done = steps.filter((s) => s.status === "done").length;
      const activeStep = steps.find((s) => s.status === "in_progress");
      subjectParts = activeStep
        ? [
            { text: `План ${done}/${steps.length}`, tone: "bright" },
            { text: ` · ${activeStep.title}`, tone: "dim" },
          ]
        : [{ text: `План ${done}/${steps.length}`, tone: "bright" }];
    } else {
      subjectParts = [{ text: "Обновление плана", tone: "bright" }];
    }
  }

  if (tool.cwd) {
    const cwdChip = `in ${shortenDirPath(tool.cwd)}`;
    if (!chips.some((c) => c.text.startsWith("in "))) {
      addChip({ text: cwdChip, tone: "plain", title: `cwd: ${tool.cwd}` });
    }
  }

  if (tool.exitCode !== undefined) {
    addChip({
      text: `exit ${tool.exitCode}`,
      tone: tool.exitCode === 0 ? "ok" : "bad",
    });
  }

  if (tool.lineCount !== undefined) {
    addChip({
      text: `${tool.lineCount} ${tool.lineCount === 1 ? "line" : "lines"}`,
      tone: "plain",
    });
  }

  if (tool.statusReason) {
    addChip({
      text: tool.statusReason,
      tone: tool.status === "failed" ? "bad" : "warn",
    });
  }

  const visibleSubject = subjectParts.map((p) => p.text).join("").trim();
  const rawTooltip =
    skillRead !== null
      ? skillRead.displayPath
      : collabAction !== null
        ? (collabAction === "send"
            ? (extractSubagentDescriptor(tool, childStreamTitle).task ?? "")
            : "")
        : tool.category === "subagent"
          ? (extractSubagentDescriptor(tool, childStreamTitle).task ?? "")
          : tool.name.toLowerCase() === "define_subagent"
            ? (parseDefineSubagentArgs(tool.rawArguments)?.description ?? "")
            : safeSummary;
  const fullTooltip =
    rawTooltip &&
    rawTooltip.trim() !== visibleSubject &&
    !/^Run\s+[\w.-]+$/i.test(rawTooltip.trim())
      ? rawTooltip
      : "";

  return {
    verb,
    subjectParts,
    schedulePrompt: schedule?.prompt ? redactSecretsInSummary(schedule.prompt) : undefined,
    fullTooltip,
    chips,
    scriptLines,
    moreScriptCount,
  };
}

export function extractToolDisplayPath(tool: XRayToolCall): string {
  return parseCleanPath(resolveToolRawInput(tool)).name;
}

/**
 * Formats a concise first-person Russian active action caption for the live series bar.
 */
export function formatActiveActionCaption(tool: XRayToolCall): ActiveActionCaption {
  const schedule = parseSchedule(tool);
  if (schedule) return { verb: "Жду", detail: schedule.delay };
  const skillRead = extractSkillRead(tool);
  if (skillRead) return { verb: "Читаю скилл", detail: truncateText(skillRead.name, 48) };
  const rawInput = resolveToolRawInput(tool);
  const safeSummary = tool.summary?.trim()
    ? formatToolSummary(tool)
    : formatToolSummary({ ...tool, summary: rawInput });

  if (tool.name.toLowerCase() === "define_subagent") {
    const spec = parseDefineSubagentArgs(tool.rawArguments);
    return {
      verb: "Настраиваю",
      detail: truncateText(spec ? spec.name : "субагента", 48),
    };
  }

  const collabAction = classifySubagentControlTool(tool);
  if (collabAction === "wait") {
    return {
      verb: "Жду",
      detail: formatRussianAwaitedSubagents(extractCollabReceiverCount(tool)),
    };
  }
  if (collabAction === "close") {
    return { verb: "Останавливаю", detail: "субагента" };
  }
  if (collabAction === "send") {
    return { verb: "Отправляю", detail: "субагенту" };
  }
  if (collabAction === "resume") {
    return { verb: "Возобновляю", detail: "субагента" };
  }

  switch (tool.category) {
    case "read": {
      const clean = parseCleanPath(rawInput);
      return { verb: "Читаю", detail: clean.name };
    }
    case "edit": {
      const clean = parseCleanPath(rawInput);
      return { verb: "Редактирую", detail: clean.name };
    }
    case "write": {
      const clean = parseCleanPath(rawInput);
      return { verb: "Записываю", detail: clean.name };
    }
    case "search": {
      const cleaned = safeSummary.replace(/^(?:Search|Grep|Find)\s+/i, "").trim();
      return { verb: "Ищу", detail: truncateText(cleaned || "в файлах", 48) };
    }
    case "web": {
      const cleaned = safeSummary.replace(/^https?:\/\//, "").replace(/\?.*$/, "");
      return { verb: "Открываю", detail: truncateText(cleaned, 48) };
    }
    case "plan": {
      return { verb: "Обновляю", detail: "план" };
    }
    case "subagent": {
      const sub = extractSubagentDescriptor(tool);
      return { verb: "Запускаю", detail: truncateText(sub.role, 48) };
    }
    case "bash": {
      const parsed = parseShellCommand(rawInput);
      if (parsed.firstProg === "rg" || parsed.firstProg === "grep") {
        const q = parsed.firstQuery?.replace(/^['"]|['"]$/g, "");
        return { verb: "Ищу", detail: q ? truncateText(q, 48) : "в файлах" };
      }
      if (parsed.parsed) {
        return { verb: "Выполняю", detail: parsed.title };
      }
      return { verb: "Выполняю", detail: truncateText(safeSummary, 48) };
    }
    default:
      return { verb: "Выполняю", detail: truncateText(safeSummary, 48) };
  }
}

export function formatActiveThinkingCaption(thinking: XRayThinking): ActiveActionCaption {
  const firstLine = thinking.text
    .split(/\r?\n/)
    .map((line) =>
      line
        .trim()
        .replace(/^(?:#{1,6}\s+|[-*•]\s+|\d+[.)]\s+|>\s+)+/, "")
        .replace(/\*\*([^*]+)\*\*/g, "$1")
        .replace(/^\*\*|\*\*$/g, "")
        .trim(),
    )
    .find((line) => line.length > 0);
  const safe = firstLine ? collapseWs(redactSecretsInSummary(firstLine)) : "";
  return {
    verb: "Думаю",
    detail: safe ? truncateText(safe, 72) : "",
  };
}

export interface ActiveSeriesSelection {
  readonly id: string;
  readonly label: string;
  readonly startedAt?: string;
  readonly extraRunningCount: number;
}

function parseOptionalTimestampMs(ts?: string): number | null {
  if (!ts) return null;
  const ms = Date.parse(ts);
  return Number.isFinite(ms) ? ms : null;
}

/**
 * Selects the displayed caption entry for an active action group:
 * - When one or more tool calls are running in parallel, chooses the earliest
 *   running tool (by `startedAt`, then `seq`, then chronological array order)
 *   and reports `extraRunningCount = runningTools.length - 1`.
 * - Otherwise falls back to the latest action (`thinking` -> "Думаю …" or tool).
 */
export function selectActiveSeriesEntry(
  actions: readonly XRayActionItem[],
): ActiveSeriesSelection | null {
  if (actions.length === 0) return null;

  let earliestRunning: XRayToolCall | null = null;
  let earliestStartMs: number | null = null;
  let runningCount = 0;

  for (const act of actions) {
    if (act.kind !== "tool_call" || act.status !== "running") continue;
    runningCount += 1;
    const actStartMs = parseOptionalTimestampMs(act.startedAt);
    if (!earliestRunning) {
      earliestRunning = act;
      earliestStartMs = actStartMs;
      continue;
    }
    const isEarlier =
      actStartMs !== null && earliestStartMs !== null && actStartMs !== earliestStartMs
        ? actStartMs < earliestStartMs
        : act.seq < earliestRunning.seq;
    if (isEarlier) {
      earliestRunning = act;
      earliestStartMs = actStartMs;
    }
  }

  if (earliestRunning) {
    const cap = formatActiveActionCaption(earliestRunning);
    return {
      id: earliestRunning.id,
      label: `${cap.verb}|${cap.detail}`,
      startedAt: earliestRunning.startedAt,
      extraRunningCount: runningCount - 1,
    };
  }

  const lastAct = actions[actions.length - 1];
  if (lastAct.kind === "thinking") {
    const cap = formatActiveThinkingCaption(lastAct);
    return {
      id: lastAct.id,
      label: `${cap.verb}|${cap.detail}`,
      startedAt: undefined,
      extraRunningCount: 0,
    };
  }

  const cap = formatActiveActionCaption(lastAct);
  return {
    id: lastAct.id,
    label: `${cap.verb}|${cap.detail}`,
    startedAt: undefined,
    extraRunningCount: 0,
  };
}

function isGroupableToolBase(action: XRayActionItem): action is XRayToolCall {
  return (
    action.kind === "tool_call" &&
    action.status === "completed" &&
    !action.error &&
    (action.exitCode === undefined || action.exitCode === 0) &&
    !action.childStreamId &&
    !action.secretFile
  );
}

/**
 * Collapses consecutive completed skill reads (2+) and consecutive completed
 * ordinary `read` tool calls (2+) into separate expandable batch entries so
 * loaded skills stay distinct and scannable alongside file reads.
 */
export function groupExpandedActions(
  actions: readonly XRayActionItem[],
): ExpandedActionEntry[] {
  const result: ExpandedActionEntry[] = [];
  let readRun: XRayToolCall[] = [];
  let skillRun: XRayToolCall[] = [];

  const flushReads = () => {
    if (readRun.length === 0) return;
    if (readRun.length === 1) {
      result.push({ kind: "action", action: readRun[0] });
    } else {
      result.push({
        kind: "read_batch",
        id: `read-batch:${readRun[0].id}:${readRun.length}`,
        tools: readRun,
      });
    }
    readRun = [];
  };

  const flushSkills = () => {
    if (skillRun.length === 0) return;
    if (skillRun.length === 1) {
      result.push({ kind: "action", action: skillRun[0] });
    } else {
      result.push({
        kind: "skill_batch",
        id: `skill-batch:${skillRun[0].id}:${skillRun.length}`,
        tools: skillRun,
      });
    }
    skillRun = [];
  };

  for (const action of actions) {
    if (isGroupableToolBase(action)) {
      if (extractSkillRead(action) !== null) {
        flushReads();
        skillRun.push(action);
        continue;
      }
      if (action.category === "read") {
        flushSkills();
        readRun.push(action);
        continue;
      }
    }
    flushReads();
    flushSkills();
    result.push({ kind: "action", action });
  }
  flushReads();
  flushSkills();
  return result;
}

export function formatRussianFileCount(count: number): string {
  const mod10 = count % 10;
  const mod100 = count % 100;
  if (mod10 === 1 && mod100 !== 11) return `${count} файл`;
  if (mod10 >= 2 && mod10 <= 4 && (mod100 < 12 || mod100 > 14)) return `${count} файла`;
  return `${count} файлов`;
}

export function formatRussianSkillCount(count: number): string {
  const mod10 = count % 10;
  const mod100 = count % 100;
  if (mod10 === 1 && mod100 !== 11) return `${count} скилл`;
  if (mod10 >= 2 && mod10 <= 4 && (mod100 < 12 || mod100 > 14)) return `${count} скилла`;
  return `${count} скиллов`;
}

export function extractUniqueSkillNames(tools: readonly XRayToolCall[]): string[] {
  const names: string[] = [];
  for (const t of tools) {
    const skill = extractSkillRead(t);
    if (skill && !names.includes(skill.name)) {
      names.push(skill.name);
    }
  }
  return names;
}

const MAX_INLINE_SKILL_NAMES = 3;

export function formatActionGroupSummary(
  actions: readonly XRayActionItem[],
  fallbackSummary: string,
): string {
  const tools = actions.filter((a): a is XRayToolCall => a.kind === "tool_call");
  if (tools.length === 0) return fallbackSummary;

  const categories: ToolDisplayCategory[] = [];
  const skillNames: string[] = [];
  let hasBash = false;
  let hasRead = false;
  let hasSearch = false;

  for (const t of tools) {
    const mayBeSkill =
      (t.summary !== undefined && SKILL_MD_HINT_RE.test(t.summary)) ||
      (t.rawArguments !== undefined && SKILL_MD_HINT_RE.test(t.rawArguments));
    if (t.category === "bash" && !mayBeSkill && hasBash && hasRead && hasSearch) {
      continue;
    }
    const cat = resolveToolDisplayCategory(t);
    if (cat === "bash") hasBash = true;
    else if (cat === "read") hasRead = true;
    else if (cat === "search") hasSearch = true;
    if (!categories.includes(cat)) categories.push(cat);
    if (cat === "skill") {
      const skill = extractSkillRead(t);
      if (skill && !skillNames.includes(skill.name)) {
        skillNames.push(skill.name);
      }
    }
  }

  const formattedCategories = categories.map((cat) => {
    if (cat !== "skill" || skillNames.length === 0) return cat;
    const preview = skillNames.slice(0, MAX_INLINE_SKILL_NAMES);
    const extra = skillNames.length - preview.length;
    return `skill (${preview.join(", ")}${extra > 0 ? ` +${extra}` : ""})`;
  });

  return `${formatRussianStepCount(actions.length)} · ${formattedCategories.join(", ")}`;
}
