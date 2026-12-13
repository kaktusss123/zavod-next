export interface ParsedPeerInvite {
  hubUrl?: string;
  token?: string;
  pin?: string;
}

const INVITE_URI_RE = /^zavod:\/\/join\/?(?:\?([^#\s]*))?(?:#.*)?$/i;
const CLI_COMMAND_RE = /(?:^|\s)(?:\S*\/)?zavod(?:-next)?\s+peer\s+join(?=\s|$)/i;
const SAFE_CLI_ARG_RE = /^[A-Za-z0-9._:/@-]+$/;

// Empty and duplicate pins must stay distinguishable from an ordinary HTTPS invite.
function pinField(values: string[]): Pick<ParsedPeerInvite, "pin"> {
  return values.length ? { pin: values.length === 1 ? values[0] : "" } : {};
}

function normalizeHubUrl(raw: string): string {
  return raw.trim().replace(/\/+$/, "");
}

export function directInviteError(url: string, pin: string): string | null {
  if (!/^[0-9a-f]{64}$/.test(pin)) {
    return "The key fingerprint is invalid. Paste the complete invite again.";
  }
  if (url && (!/^https:\/\//i.test(url) || inviteAddressKind(url) === "invalid")) {
    return "Direct connections require an HTTPS URL.";
  }
  return null;
}

export function inviteAddressKind(raw: string): "remote" | "local" | "invalid" {
  if (!/^https?:\/\//i.test(raw) || /[?#\\\s]/.test(raw)) return "invalid";
  try {
    const { hostname, username, password, protocol } = new URL(raw);
    if (username || password || hostname === "0.0.0.0" || hostname === "[::]") return "invalid";
    if (/^127\.\d+\.\d+\.\d+$/.test(hostname) || hostname === "[::1]") return "local";
    if (hostname === "localhost" || hostname.endsWith(".localhost")) {
      return protocol === "https:" ? "local" : "invalid";
    }
    return protocol === "https:" ? "remote" : "invalid";
  } catch {
    return "invalid";
  }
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
    ...pinField(params.getAll("pin")),
  };
}

const KNOWN_CLI_FLAGS = new Set([
  "--hub",
  "-hub",
  "--token",
  "-token",
  "--pin",
  "-pin",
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
  const pins: string[] = [];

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
    } else if (arg === "--pin" || arg === "-pin") {
      const next = args[i + 1];
      pins.push(next && !isKnownCliFlag(next) ? next : "");
    } else if (arg.startsWith("--pin=") || arg.startsWith("-pin=")) {
      pins.push(arg.slice(arg.indexOf("=") + 1));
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
    ...pinField(pins),
  };
}

/**
 * Formats a single-line shareable ZAVOD peer invite code:
 * `zavod://join?url=<encoded>&token=<encoded>[&pin=<sha256>]`.
 */
export function formatInviteCode(hubUrl: string, token: string, pin?: string): string {
  const normalizedUrl = normalizeHubUrl(hubUrl);
  const trimmedToken = token.trim();
  const code = `zavod://join?url=${encodeURIComponent(normalizedUrl)}&token=${encodeURIComponent(trimmedToken)}`;
  return pin === undefined ? code : `${code}&pin=${encodeURIComponent(pin)}`;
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
  pin?: string,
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
  if (pin !== undefined) {
    parts.push("--pin", shellQuote(pin));
  }
  return parts.join(" ");
}
