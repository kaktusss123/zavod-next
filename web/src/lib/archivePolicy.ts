import type { Schemas, SessionSummary } from "../gen/client.js";

export type ArchiveBlockReason = Schemas["ArchiveBlockReason"];
export type ArchiveConnectionBlockCode = "offline" | "reconciling" | "epoch";

export interface ArchiveConnectionBlock {
  readonly code: ArchiveConnectionBlockCode;
  readonly message: string;
}

export interface ArchiveConnectionEnv {
  readonly wsConnected: boolean;
  readonly nodeOnline: boolean;
  readonly summarySynced: boolean;
  readonly currentEpoch?: string | undefined;
}

export interface ArchiveBlockInfo {
  readonly code: ArchiveBlockReason | ArchiveConnectionBlockCode | "legacy";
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
 * active, waiting for input, errored, uncertain, or holding non-paused queued
 * items whose executability cannot be verified without backend policy.
 * Conservatively keep those visible in the main list so operator attention is
 * never silently buried.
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
    item.hasUncertain ||
    (!item.queuePaused && item.queuedCount > 0)
  );
}

export function isArchivedGroupItem(item: SessionSummary): boolean {
  return Boolean(item.archivedAt) && !isLegacyPinnedInMain(item);
}

/**
 * Evaluates connection and freshness blockers for archive actions.
 * When `expectedEpoch` is provided, an epoch mismatch takes precedence even if
 * the connection dropped or summary sync is pending.
 */
export function getArchiveConnectionBlock(
  env: ArchiveConnectionEnv,
  expectedEpoch?: string,
): ArchiveConnectionBlock | null {
  if (expectedEpoch !== undefined && env.currentEpoch !== expectedEpoch) {
    return {
      code: "epoch",
      message: "Эпоха узла изменилась",
    };
  }
  if (!env.wsConnected) {
    return {
      code: "offline",
      message: "Связь с сервером потеряна",
    };
  }
  if (!env.nodeOnline) {
    return {
      code: "offline",
      message: "Узел не в сети",
    };
  }
  if (!env.summarySynced) {
    return {
      code: "reconciling",
      message: "Ожидается сверка состояния с узлом",
    };
  }
  return null;
}

/**
 * Evaluates item-level archive hide restrictions without connection checks.
 * For modern nodes (`item.archive` present), relies strictly on `archive.blockedBy`
 * from the backend without duplicating raw status/dialog business logic.
 */
export function getArchiveItemBlockReason(
  item: SessionSummary,
): ArchiveBlockInfo | null {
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
    if (
      blockedBy === "running" &&
      item.status !== "running" &&
      item.status !== "stopping" &&
      item.status !== "waiting_input" &&
      (item.runningSubagentCount ?? 0) > 0
    ) {
      return {
        code: blockedBy,
        message: "Нельзя скрыть в архив, пока выполняются дочерние агенты",
      };
    }
    return {
      code: blockedBy,
      message: BLOCKED_BY_MESSAGES[blockedBy],
    };
  }
  return null;
}

/**
 * Evaluates whether hiding a session in archive is blocked by connection
 * freshness or item-level backend policy.
 */
export function getArchiveBlockReason(
  item: SessionSummary,
  env: ArchiveConnectionEnv,
): ArchiveBlockInfo | null {
  return getArchiveConnectionBlock(env) ?? getArchiveItemBlockReason(item);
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
        "Очередь не на паузе. Если сообщение станет доступно для отправки, оно может отправиться автоматически, а задача вернётся в список.",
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
