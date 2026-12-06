import type { Schemas, Session, SessionSummary } from "../gen/client.js";

export type ArchiveBlockReason = Schemas["ArchiveBlockReason"];

export interface ArchiveBlockInfo {
  readonly code: ArchiveBlockReason | "offline" | "reconciling" | "legacy";
  readonly message: string;
}

export interface ArchiveWarningInfo {
  readonly requiresConfirmation: boolean;
  readonly message: string;
  readonly signature: string;
}

export type GuardedArchiveValidation =
  | { readonly ok: true; readonly archiveRevision: number }
  | { readonly ok: false; readonly reason: string };

const BLOCKED_BY_MESSAGES: Readonly<Record<ArchiveBlockReason, string>> = {
  running: "Нельзя скрыть в архив во время выполнения хода",
  dialog: "Нельзя скрыть в архив, пока ожидается ответ на запрос",
  delivery: "Нельзя скрыть в архив во время отправки сообщения",
  queue: "Нельзя скрыть в архив с активной очередью сообщений",
};

export function isLegacyNodeSession(item: SessionSummary): boolean {
  return item.archive === undefined;
}

/**
 * Older nodes without ArchivePolicy may still report an archived session as
 * active, waiting for input, errored, or uncertain. Keep those visible in the
 * main list so operator attention is never silently buried.
 */
export function isLegacyPinnedInMain(item: SessionSummary): boolean {
  if (!item.archivedAt || item.archive !== undefined) {
    return false;
  }
  return (
    item.status === "running" ||
    item.status === "stopping" ||
    item.status === "waiting_input" ||
    item.status === "error" ||
    item.pendingDialogsCount > 0 ||
    item.hasUncertain
  );
}

export function isArchivedGroupItem(item: SessionSummary): boolean {
  return Boolean(item.archivedAt) && !isLegacyPinnedInMain(item);
}

/**
 * Evaluates whether hiding a session in archive is blocked.
 * For modern nodes (`item.archive` present), relies strictly on `archive.blockedBy`
 * from the backend without duplicating raw status/dialog business logic.
 */
export function getArchiveBlockReason(
  item: SessionSummary,
  opts: {
    readonly nodeOnline: boolean;
    readonly wsConnected: boolean;
    readonly summarySynced: boolean;
  },
): ArchiveBlockInfo | null {
  if (!opts.wsConnected) {
    return {
      code: "offline",
      message: "Недоступно без связи с сервером",
    };
  }
  if (!opts.nodeOnline) {
    return {
      code: "offline",
      message: "Недоступно, пока узел не в сети",
    };
  }
  if (!opts.summarySynced) {
    return {
      code: "reconciling",
      message: "Ожидается сверка состояния с узлом",
    };
  }
  // Restoring an archived session is not blocked by archive hide restrictions.
  if (item.archivedAt) {
    return null;
  }
  if (!item.archive) {
    return {
      code: "legacy",
      message: "Узел не поддерживает безопасное архивирование с проверкой версии",
    };
  }
  const blockedBy = item.archive.blockedBy;
  if (blockedBy) {
    return {
      code: blockedBy,
      message: BLOCKED_BY_MESSAGES[blockedBy],
    };
  }
  return null;
}

export function getArchiveWarningInfo(item: SessionSummary): ArchiveWarningInfo {
  const requiresConfirmation = Boolean(item.archive?.requiresConfirmation);
  const hasPausedQueue = item.queuePaused && item.queuedCount > 0;
  const hasQueued = item.queuedCount > 0;
  const hasUncertain = item.hasUncertain;

  let message = "";
  if (requiresConfirmation) {
    if ((hasPausedQueue || hasQueued) && hasUncertain) {
      message =
        "В задаче сохранены очередь на паузе и неопределённый статус доставки. После скрытия в архив пауза очереди и неопределённость останутся без изменений до сверки.";
    } else if (hasPausedQueue || hasQueued) {
      message =
        "В задаче есть сообщения в очереди на паузе. После скрытия в архив пауза очереди сохранится, сообщения не отправятся автоматически.";
    } else if (hasUncertain) {
      message =
        "В задаче есть неопределённый статус доставки. После скрытия в архив неопределённость сохранится до сверки.";
    } else {
      message =
        "В задаче есть неразобранное состояние (пауза очереди или неопределённая доставка). При скрытии в архив оно сохранится.";
    }
  }

  const signature = [
    requiresConfirmation ? "1" : "0",
    item.archive?.blockedBy ?? "",
    hasPausedQueue ? "pq" : hasQueued ? "q" : "",
    hasUncertain ? "u" : "",
    String(item.queuedCount),
  ].join("|");

  return { requiresConfirmation, message, signature };
}

export function validateGuardedArchiveResponse(
  response: Session,
  action: "hide" | "restore",
  expectedSessionId?: string,
): GuardedArchiveValidation {
  if (expectedSessionId !== undefined && response.id !== expectedSessionId) {
    return {
      ok: false,
      reason: "Сервер вернул ответ для другой задачи (несовпадение ID).",
    };
  }
  if (
    typeof response.archiveRevision !== "number" ||
    !Number.isInteger(response.archiveRevision) ||
    response.archiveRevision < 1
  ) {
    return {
      ok: false,
      reason: "Сервер не подтвердил версию архива (отсутствует archiveRevision).",
    };
  }
  const isArchived = Boolean(response.archivedAt);
  if (action === "hide" && !isArchived) {
    return {
      ok: false,
      reason: "Сервер вернул ответ 200, но задача не перешла в архив.",
    };
  }
  if (action === "restore" && isArchived) {
    return {
      ok: false,
      reason: "Сервер вернул ответ 200, но задача осталась в архиве.",
    };
  }
  return { ok: true, archiveRevision: response.archiveRevision };
}
