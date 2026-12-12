import { ApiError } from "./api.js";

const SCP_PATTERN = /^([A-Za-z0-9._-]+)@([A-Za-z0-9._-]+):(.+)$/;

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

    if (lower.includes("timed out")) {
      return {
        message: "Клонирование превысило лимит времени (2 мин).",
      };
    }

    if (rawMsg) {
      return { message: rawMsg };
    }
  }

  return {
    message:
      err instanceof Error && err.message
        ? err.message
        : "Не удалось клонировать репозиторий.",
  };
}
