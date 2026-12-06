import type { Schemas, SessionSummary } from "../gen/client.js";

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

/**
 * Builds the confirmation warning for guarded archive hides.
 * Distinguishes a genuinely paused queue from non-paused queued entries
 * when `queuePaused` is false, and calls out delivery uncertainty separately.
 */
export function getArchiveWarningInfo(item: SessionSummary): ArchiveWarningInfo {
  const requiresConfirmation = Boolean(item.archive?.requiresConfirmation);
  const hasPausedQueue = item.queuePaused && item.queuedCount > 0;
  const hasNonRunnableQueue = !item.queuePaused && item.queuedCount > 0;
  const hasUncertain = item.hasUncertain;

  let message = "";
  if (requiresConfirmation) {
    const parts: string[] = [];
    if (hasPausedQueue) {
      parts.push(
        "Очередь на паузе — после скрытия пауза сохранится, сообщения не отправятся автоматически.",
      );
    } else if (hasNonRunnableQueue) {
      parts.push(
        "Очередь не на паузе. После исправления сообщения отправка может начаться автоматически, и задача вернётся в список.",
      );
    }
    if (hasUncertain) {
      parts.push(
        "Есть неопределённый статус доставки — он сохранится в архиве до сверки.",
      );
    }
    if (parts.length === 0) {
      parts.push(
        "В задаче есть неразобранное состояние очереди или доставки. После скрытия оно сохранится до сверки.",
      );
    }
    message = parts.join(" ");
  }

  const signature = [
    requiresConfirmation ? "1" : "0",
    item.archive?.blockedBy ?? "",
    item.queuePaused ? "p" : "r",
    hasPausedQueue ? "pq" : hasNonRunnableQueue ? "nrq" : "",
    hasUncertain ? "u" : "",
    String(item.queuedCount),
  ].join("|");

  return { requiresConfirmation, message, signature };
}
