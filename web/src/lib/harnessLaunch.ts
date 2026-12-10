const MAX_LAUNCH_COMMAND_ARGS = 64;
const MAX_LAUNCH_ENV_VARS = 128;

const RESERVED_LAUNCH_ENV_KEYS = new Set([
  "ZAVOD_WATCHDOG_MODE",
  "ZAVOD_PARENT_WATCHDOG_FD",
]);

export type ParseLaunchCommandResult =
  | { readonly ok: true; readonly argv: string[] }
  | { readonly ok: false; readonly error: string };

export type ParseLaunchEnvResult =
  | { readonly ok: true; readonly env: Record<string, string> }
  | { readonly ok: false; readonly error: string };

export function parseLaunchCommand(raw: string): ParseLaunchCommandResult {
  if (raw.includes("\0")) {
    return {
      ok: false,
      error: "Команда запуска не может содержать нулевой байт.",
    };
  }

  const argv: string[] = [];
  let mode: "plain" | "single" | "double" = "plain";
  let token = "";
  let hasToken = false;

  for (let i = 0; i < raw.length; i += 1) {
    const ch = raw[i]!;

    if (mode === "plain") {
      if (/\s/.test(ch)) {
        if (hasToken) {
          argv.push(token);
          token = "";
          hasToken = false;
        }
        continue;
      }
      if (ch === "'") {
        mode = "single";
        hasToken = true;
        continue;
      }
      if (ch === '"') {
        mode = "double";
        hasToken = true;
        continue;
      }
      if (ch === "\\") {
        if (i + 1 >= raw.length) {
          return {
            ok: false,
            error: "Незавершённое экранирование в конце команды запуска.",
          };
        }
        token += raw[i + 1]!;
        i += 1;
        hasToken = true;
        continue;
      }
      token += ch;
      hasToken = true;
      continue;
    }

    if (mode === "single") {
      if (ch === "'") {
        mode = "plain";
      } else {
        token += ch;
      }
      continue;
    }

    // mode === "double"
    if (ch === '"') {
      mode = "plain";
      continue;
    }
    if (ch === "\\" && i + 1 < raw.length) {
      const next = raw[i + 1]!;
      if (next === '"' || next === "\\") {
        token += next;
        i += 1;
        continue;
      }
    }
    token += ch;
  }

  if (mode !== "plain") {
    return {
      ok: false,
      error: "Незакрытая кавычка в команде запуска.",
    };
  }

  if (hasToken) {
    argv.push(token);
  }

  if (argv.length > 0 && argv[0]!.trim().length === 0) {
    return {
      ok: false,
      error: "Исполняемый файл команды запуска не может быть пустым.",
    };
  }

  if (argv.length > MAX_LAUNCH_COMMAND_ARGS) {
    return {
      ok: false,
      error: `Слишком много аргументов в команде запуска (максимум ${MAX_LAUNCH_COMMAND_ARGS}).`,
    };
  }

  return { ok: true, argv };
}

function formatLaunchArg(arg: string): string {
  if (arg.length === 0) {
    return '""';
  }
  if (!/[\s'"\\]/.test(arg)) {
    return arg;
  }
  if (!arg.includes("'")) {
    return `'${arg}'`;
  }
  const escaped = arg.replace(/\\/g, "\\\\").replace(/"/g, '\\"');
  return `"${escaped}"`;
}

export function formatLaunchCommand(argv: readonly string[]): string {
  return argv.map(formatLaunchArg).join(" ");
}

function unquoteEnvValue(rawValue: string): string {
  const trimmed = rawValue.trim();
  if (trimmed.length < 2) {
    return rawValue;
  }

  if (trimmed.startsWith("'") && trimmed.endsWith("'")) {
    const inner = trimmed.slice(1, -1);
    if (!inner.includes("'")) {
      return inner;
    }
    return rawValue;
  }

  if (trimmed.startsWith('"') && trimmed.endsWith('"')) {
    let unquoted = "";
    for (let i = 1; i < trimmed.length - 1; i += 1) {
      const ch = trimmed[i]!;
      if (ch === "\\") {
        if (i + 1 >= trimmed.length - 1) {
          return rawValue;
        }
        const next = trimmed[i + 1]!;
        if (next === '"' || next === "\\") {
          unquoted += next;
          i += 1;
          continue;
        }
      }
      if (ch === '"') {
        return rawValue;
      }
      unquoted += ch;
    }
    return unquoted;
  }

  return rawValue;
}

export function parseLaunchEnv(raw: string): ParseLaunchEnvResult {
  const env: Record<string, string> = {};
  let count = 0;
  const lines = raw.split(/\r?\n/);

  for (let i = 0; i < lines.length; i += 1) {
    const lineNumber = i + 1;
    const line = lines[i]!;

    if (line.includes("\0")) {
      return {
        ok: false,
        error: `Строка ${lineNumber}: значение не может содержать нулевой байт.`,
      };
    }

    const leadingTrimmed = line.trimStart();
    if (leadingTrimmed.length === 0 || leadingTrimmed.startsWith("#")) {
      continue;
    }

    const body = leadingTrimmed.replace(/^export[ \t]+/, "");
    const eqIndex = body.indexOf("=");
    if (eqIndex === -1) {
      return {
        ok: false,
        error: `Строка ${lineNumber}: ожидается формат KEY=VALUE.`,
      };
    }

    const key = body.slice(0, eqIndex);
    if (key.length === 0 || /[\s=]/.test(key)) {
      return {
        ok: false,
        error: `Строка ${lineNumber}: некорректное имя переменной.`,
      };
    }

    if (RESERVED_LAUNCH_ENV_KEYS.has(key.toUpperCase())) {
      return {
        ok: false,
        error: `Строка ${lineNumber}: переменная ${key} зарезервирована и не может быть переопределена.`,
      };
    }

    if (!Object.hasOwn(env, key)) {
      if (count >= MAX_LAUNCH_ENV_VARS) {
        return {
          ok: false,
          error: `Строка ${lineNumber}: слишком много переменных окружения (максимум ${MAX_LAUNCH_ENV_VARS}).`,
        };
      }
      count += 1;
    }

    const value = unquoteEnvValue(body.slice(eqIndex + 1));
    Object.defineProperty(env, key, {
      value,
      enumerable: true,
      writable: true,
      configurable: true,
    });
  }

  return { ok: true, env };
}

function formatLaunchEnvValue(value: string): string {
  if (unquoteEnvValue(value) === value) {
    return value;
  }
  if (!value.includes("'")) {
    return `'${value}'`;
  }
  const escaped = value.replace(/\\/g, "\\\\").replace(/"/g, '\\"');
  return `"${escaped}"`;
}

export function formatLaunchEnv(env: Record<string, string>): string {
  return Object.keys(env)
    .sort()
    .map((key) => `${key}=${formatLaunchEnvValue(env[key]!)}`)
    .join("\n");
}
