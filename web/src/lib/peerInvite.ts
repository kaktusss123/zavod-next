export interface ParsedPeerInvite {
  hubUrl?: string;
  token?: string;
}

const INVITE_URI_RE = /^zavod:\/\/join\/?(?:\?([^#\s]*))?(?:#.*)?$/i;
const CLI_COMMAND_RE = /(?:^|[\s\r\n])(?:\S*\/)?zavod\s+peer\s+join(?=\s|$)/i;
const SAFE_CLI_ARG_RE = /^[A-Za-z0-9._:/@-]+$/;

function normalizeHubUrl(raw: string): string {
  return raw.trim().replace(/\/+$/, "");
}

function shellQuote(value: string): string {
  if (SAFE_CLI_ARG_RE.test(value)) {
    return value;
  }
  return `'${value.replace(/'/g, `'\\''`)}'`;
}

function tokenizeCliArgs(input: string): string[] {
  const tokens: string[] = [];
  let current = "";
  let quote: "'" | '"' | null = null;
  let escaping = false;

  for (let i = 0; i < input.length; i += 1) {
    const ch = input[i];

    if (escaping) {
      // Handle shell line-continuation backslash-newline
      if (ch !== "\n" && ch !== "\r") {
        current += ch;
      }
      escaping = false;
      continue;
    }

    if (quote === "'") {
      if (ch === "'") {
        quote = null;
      } else {
        current += ch;
      }
      continue;
    }

    if (quote === '"') {
      if (ch === "\\") {
        escaping = true;
      } else if (ch === '"') {
        quote = null;
      } else {
        current += ch;
      }
      continue;
    }

    if (ch === "\\") {
      escaping = true;
      continue;
    }

    if (ch === "'" || ch === '"') {
      quote = ch;
      continue;
    }

    if (/\s/.test(ch)) {
      if (current.length > 0) {
        tokens.push(current);
        current = "";
      }
      continue;
    }

    current += ch;
  }

  if (current.length > 0) {
    tokens.push(current);
  }

  return tokens;
}

function parseInviteUri(trimmed: string): ParsedPeerInvite | null {
  const match = INVITE_URI_RE.exec(trimmed);
  if (!match) return null;

  const query = match[1] ?? "";
  if (!query) return null;

  const params = new URLSearchParams(query);
  const rawUrl = params.get("url") ?? params.get("hub") ?? "";
  const rawToken = params.get("token") ?? "";

  const hubUrl = normalizeHubUrl(rawUrl);
  const token = rawToken.trim();

  if (!hubUrl && !token) {
    return null;
  }

  return {
    ...(hubUrl ? { hubUrl } : {}),
    ...(token ? { token } : {}),
  };
}

const KNOWN_CLI_FLAGS = new Set([
  "--hub",
  "-hub",
  "--token",
  "-token",
  "--name",
  "-name",
  "--data-dir",
  "-data-dir",
  "--url",
  "-url",
  "-h",
  "--help",
  "-help",
]);

function isKnownCliFlag(arg: string): boolean {
  if (KNOWN_CLI_FLAGS.has(arg)) {
    return true;
  }
  const eqIdx = arg.indexOf("=");
  if (eqIdx > 0) {
    return KNOWN_CLI_FLAGS.has(arg.slice(0, eqIdx));
  }
  return false;
}

function parseJoinCliCommand(raw: string): ParsedPeerInvite | null {
  const match = CLI_COMMAND_RE.exec(raw);
  if (!match) return null;

  const tail = raw.slice(match.index + match[0].length);
  const args = tokenizeCliArgs(tail);

  let hubUrl = "";
  let token = "";

  for (let i = 0; i < args.length; i += 1) {
    const arg = args[i];
    if (arg === "--hub" || arg === "-hub") {
      const next = args[i + 1];
      if (next && !isKnownCliFlag(next)) {
        hubUrl = next;
        i += 1;
      }
    } else if (arg.startsWith("--hub=") || arg.startsWith("-hub=")) {
      hubUrl = arg.slice(arg.indexOf("=") + 1);
    } else if (arg === "--token" || arg === "-token") {
      const next = args[i + 1];
      if (next && !isKnownCliFlag(next)) {
        token = next;
        i += 1;
      }
    } else if (arg.startsWith("--token=") || arg.startsWith("-token=")) {
      token = arg.slice(arg.indexOf("=") + 1);
    }
  }

  const normalizedUrl = normalizeHubUrl(hubUrl);
  const cleanedHubUrl =
    normalizedUrl === "<hub-url>" || normalizedUrl === "<url>" ? "" : normalizedUrl;
  const cleanedToken = token.trim();

  if (!cleanedHubUrl && !cleanedToken) {
    return null;
  }

  return {
    ...(cleanedHubUrl ? { hubUrl: cleanedHubUrl } : {}),
    ...(cleanedToken ? { token: cleanedToken } : {}),
  };
}

/**
 * Formats a single-line shareable ZAVOD peer invite code:
 * `zavod://join?url=<encoded>&token=<encoded>`.
 */
export function formatInviteCode(hubUrl: string, token: string): string {
  const normalizedUrl = normalizeHubUrl(hubUrl);
  const trimmedToken = token.trim();
  return `zavod://join?url=${encodeURIComponent(normalizedUrl)}&token=${encodeURIComponent(trimmedToken)}`;
}

/**
 * Parses either a `zavod://join?url=...&token=...` invite URI or a
 * `zavod peer join --hub ... --token ...` CLI command.
 * Returns `null` for plain URLs, plain tokens, or malformed input.
 */
export function parseInviteInput(raw: string): ParsedPeerInvite | null {
  const trimmed = raw.trim();
  if (!trimmed) return null;

  const fromUri = parseInviteUri(trimmed);
  if (fromUri) return fromUri;

  return parseJoinCliCommand(raw);
}

/**
 * Formats the CLI fallback command matching `zavod peer invite` output.
 */
export function formatJoinCliCommand(
  hubUrl: string,
  token: string,
  name?: string,
): string {
  const normalizedUrl = normalizeHubUrl(hubUrl) || "<hub-url>";
  const trimmedToken = token.trim();
  const trimmedName = name?.trim() ?? "";

  const parts = [
    "zavod peer join",
    "--hub",
    normalizedUrl === "<hub-url>" ? normalizedUrl : shellQuote(normalizedUrl),
    "--token",
    shellQuote(trimmedToken),
  ];
  if (trimmedName) {
    parts.push("--name", shellQuote(trimmedName));
  }
  return parts.join(" ");
}
