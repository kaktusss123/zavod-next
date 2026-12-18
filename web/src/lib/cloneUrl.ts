import type { ProjectClonePhase, ProjectCloneProgress } from "../gen/client.js";
import { ApiError } from "./api.js";

const SCP_PATTERN = /^([A-Za-z0-9._-]+)@([A-Za-z0-9._-]+):(.+)$/;
const URL_CREDS_PATTERN = /([A-Za-z][A-Za-z0-9+.-]*:\/\/)([^/\s]+)@/g;

/**
 * Scrubs embedded `user:token@` credentials from remote git URLs before display or storage.
 */
export function redactCloneUrlCredentials(raw: string): string {
  return raw.replace(URL_CREDS_PATTERN, "$1***@");
}

/**
 * Returns true if the user's input looks like a remote git repository URL
 * (https://, http://, ssh://, or SCP-style git@host:org/repo).
 */
export function isLikelyGitCloneUrl(raw: string): boolean {
  const trimmed = raw.trim();
  if (!trimmed || /\s/.test(trimmed) || trimmed.startsWith("-")) return false;
  if (/^(?:https?|ssh):\/\/[^/\s]+\/.+/i.test(trimmed)) return true;
  const scp = SCP_PATTERN.exec(trimmed);
  return Boolean(scp && scp[3] && !scp[3].startsWith("-"));
}

/**
 * Derives a default destination folder name from a remote git URL for live UI preview.
 * Returns null if the URL does not contain a usable repository segment yet.
 */
export function deriveCloneFolderName(raw: string): string | null {
  const trimmed = raw.trim();
  if (!trimmed || /\s/.test(trimmed) || trimmed.startsWith("-")) return null;

  let repoPath = "";
  if (trimmed.includes("://")) {
    try {
      const parsed = new URL(trimmed);
      const protocol = parsed.protocol.toLowerCase();
      if (protocol !== "https:" && protocol !== "http:" && protocol !== "ssh:") {
        return null;
      }
      if (!parsed.hostname) return null;
      repoPath = parsed.pathname;
    } catch {
      return null;
    }
  } else {
    const scp = SCP_PATTERN.exec(trimmed);
    if (!scp) return null;
    repoPath = scp[3];
  }

  const stripped = repoPath.split(/[?#]/, 1)[0].replace(/\/+$/, "");
  if (!stripped) return null;
  const idx = stripped.lastIndexOf("/");
  let segment = idx >= 0 ? stripped.slice(idx + 1) : stripped;
  if (segment.toLowerCase().endsWith(".git")) {
    segment = segment.slice(0, -4);
  }
  segment = segment.trim();
  if (
    !segment ||
    segment === "." ||
    segment === ".." ||
    segment.startsWith("-") ||
    segment.includes("/") ||
    segment.includes("\\")
  ) {
    return null;
  }
  return segment;
}

export interface FormattedCloneError {
  readonly message: string;
  readonly hint?: string;
  readonly conflictPath?: string;
}

const EXISTING_DIR_RE = /directory\s+(.+?)\s+already exists/i;

/**
 * Converts a backend error message string (from HTTP ApiError or an async
 * ProjectCloneJob.error) into a clear Russian message with actionable hints.
 */
export function formatCloneErrorMessage(
  rawMsg: string,
  fallbackDestPath?: string | null,
): FormattedCloneError {
  const trimmed = rawMsg.trim();
  const lower = trimmed.toLowerCase();

  if (lower.includes("clone already in progress")) {
    return {
      message: "Клонирование в эту папку уже выполняется.",
      hint: "Дождитесь завершения текущего клонирования или укажите другое имя папки.",
    };
  }
  if (lower.includes("already exists and is not a directory")) {
    return {
      message: "По этому пути уже существует файл (не папка).",
      hint: "Укажите другое имя папки или другой каталог назначения.",
    };
  }
  const existingMatch = EXISTING_DIR_RE.exec(trimmed);
  if (existingMatch || lower.includes("already exists")) {
    const conflictPath = existingMatch?.[1]?.trim() || fallbackDestPath || undefined;
    return {
      message: conflictPath
        ? `Папка уже существует: ${conflictPath}`
        : "Целевая папка уже существует.",
      hint: "Можно выбрать существующую папку или указать другое имя.",
      ...(conflictPath ? { conflictPath } : {}),
    };
  }

  if (lower.includes("ssh authentication failed") || lower.includes("publickey")) {
    return {
      message: "Не удалось авторизоваться по SSH.",
      hint: "Проверьте SSH-ключи на машине или используйте HTTPS URL.",
    };
  }

  if (lower.includes("host key verification failed")) {
    return {
      message: "SSH-хост не подтверждён в known_hosts.",
      hint: "Добавьте ключ хоста на машине или используйте HTTPS URL.",
    };
  }

  if (lower.includes("authentication required") || lower.includes("credentials rejected")) {
    return {
      message: "Репозиторий требует авторизацию.",
      hint: "Настройте токен в Настройках → GitHub / GitLab или используйте SSH URL.",
    };
  }

  if (lower.includes("repository not found") || lower.includes("not found or inaccessible")) {
    return {
      message: "Репозиторий не найден или нет доступа.",
      hint: "Проверьте URL и права доступа на этой машине.",
    };
  }

  if (lower.includes("could not resolve remote host")) {
    return {
      message: "Не удалось найти удалённый хост.",
      hint: "Проверьте адрес сервера и сетевое соединение на машине.",
    };
  }

  if (lower.includes("stalled without progress")) {
    return {
      message: "Клонирование остановилось: нет новых данных более 2 мин.",
      hint: "Проверьте сетевое соединение на машине и попробуйте снова.",
    };
  }

  if (lower.includes("timed out")) {
    return {
      message: lower.includes("2m")
        ? "Клонирование превысило лимит времени (2 мин)."
        : "Клонирование превысило лимит времени.",
    };
  }

  return {
    message: trimmed || "Не удалось клонировать репозиторий.",
  };
}

/**
 * Converts a backend `cloneProject` error into a clear Russian message with
 * actionable hints (auth guidance or existing-directory recovery path).
 */
export function formatCloneProjectError(
  err: unknown,
  fallbackDestPath?: string | null,
): FormattedCloneError {
  if (err instanceof ApiError) {
    const rawMsg = err.message || "";
    const lower = rawMsg.toLowerCase();

    if (err.code === "conflict" || err.status === 409) {
      if (lower.includes("clone already in progress")) {
        return {
          message: "Клонирование в эту папку уже выполняется.",
          hint: "Дождитесь завершения текущего клонирования или укажите другое имя папки.",
        };
      }
      if (lower.includes("already exists and is not a directory")) {
        return {
          message: "По этому пути уже существует файл (не папка).",
          hint: "Укажите другое имя папки или другой каталог назначения.",
        };
      }
      const match = EXISTING_DIR_RE.exec(rawMsg);
      const conflictPath = match?.[1]?.trim() || fallbackDestPath || undefined;
      return {
        message: conflictPath
          ? `Папка уже существует: ${conflictPath}`
          : "Целевая папка уже существует.",
        hint: "Можно выбрать существующую папку или указать другое имя.",
        ...(conflictPath ? { conflictPath } : {}),
      };
    }

    if (err.code === "forbidden" || err.status === 403) {
      return {
        message: "Нет доступа к выбранной папке на этой машине.",
      };
    }

    if (err.code === "not_found" || err.status === 404) {
      return {
        message: "Указанная родительская папка не найдена на этой машине.",
      };
    }

    if (err.code === "node_offline" || err.status === 503) {
      return {
        message: "Машина сейчас не в сети.",
      };
    }

    return formatCloneErrorMessage(rawMsg, fallbackDestPath);
  }

  return {
    message:
      err instanceof Error && err.message
        ? err.message
        : "Не удалось клонировать репозиторий.",
  };
}

/**
 * Extracts a clean display host from a remote git URL (e.g. `github.com`).
 */
export function extractCloneHost(rawUrl: string): string | null {
  const trimmed = rawUrl.trim();
  if (!trimmed) return null;
  if (trimmed.includes("://")) {
    try {
      return new URL(trimmed).hostname || null;
    } catch {
      return null;
    }
  }
  const scp = SCP_PATTERN.exec(trimmed);
  return scp?.[2] || null;
}

/**
 * Returns the parent directory of an absolute POSIX destination path.
 */
export function parentDirectoryOfPath(destPath: string): string {
  const clean = destPath.replace(/\/+$/, "");
  const idx = clean.lastIndexOf("/");
  if (idx <= 0) return idx === 0 ? "/" : "";
  return clean.slice(0, idx);
}

/**
 * Formats an epoch millisecond timestamp as an ISO-8601 UTC string.
 */
export function toIsoTimestamp(ms: number): string {
  return new Date(ms).toISOString();
}

/**
 * Formats an elapsed millisecond duration as `m:ss` (e.g. `0:14`, `2:05`).
 */
export function formatCloneElapsed(elapsedMs: number): string {
  const totalSec = Math.max(0, Math.floor(elapsedMs / 1000));
  const mins = Math.floor(totalSec / 60);
  const secs = totalSec % 60;
  return `${mins}:${secs.toString().padStart(2, "0")}`;
}

/**
 * Maps a structured git clone phase to a concise Russian stage label.
 */
export function formatClonePhaseLabel(
  phase: ProjectClonePhase | undefined,
  url?: string,
): string {
  switch (phase) {
    case "connecting": {
      const host = url ? extractCloneHost(url) : null;
      return host ? `Подключение к ${host}…` : "Подключение…";
    }
    case "enumerating":
      return "Подсчёт объектов";
    case "counting":
      return "Подготовка объектов";
    case "compressing":
      return "Сжатие объектов";
    case "receiving":
      return "Загрузка объектов";
    case "resolving":
      return "Сборка дельт";
    case "checkout":
      return "Распаковка файлов";
    case "finalizing":
      return "Завершение…";
    default:
      return "Клонирование…";
  }
}

/**
 * Formats structured clone telemetry metrics (percent, objects, bytes, rate, elapsed)
 * into a compact monospace summary string.
 */
export function formatCloneTelemetry(
  progress: ProjectCloneProgress | undefined,
  elapsedMs: number,
): string {
  const parts: string[] = [];
  if (progress?.percent !== undefined) {
    parts.push(`${progress.percent}%`);
  }
  if (progress?.bytesReceived) {
    parts.push(progress.bytesReceived);
    if (progress.transferRate) {
      parts.push(progress.transferRate);
    }
  } else if (progress?.objectsDone !== undefined) {
    if (progress.objectsTotal !== undefined && progress.objectsTotal > 0) {
      parts.push(
        `${progress.objectsDone.toLocaleString("ru-RU")} / ${progress.objectsTotal.toLocaleString("ru-RU")}`,
      );
    } else {
      parts.push(`${progress.objectsDone.toLocaleString("ru-RU")} об.`);
    }
  }
  parts.push(formatCloneElapsed(elapsedMs));
  return parts.join(" · ");
}
