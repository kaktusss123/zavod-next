import type { Session, SessionSummary } from "../gen/client.js";
import { ApiError } from "./api.js";
import {
  getArchiveConnectionBlock,
  getArchiveItemBlockReason,
  getArchiveWarningInfo,
  type ArchiveConnectionBlock,
  type ArchiveConnectionEnv,
} from "./archivePolicy.js";

export type ArchiveAction = "hide" | "restore";

export type ArchiveErrorKind =
  | "conflict"
  | "doubtful"
  | "uncertain"
  | "offline"
  | "epoch"
  | "error";

export interface ClassifiedArchiveError {
  readonly kind: ArchiveErrorKind;
  readonly message: string;
  readonly shouldReconcile: boolean;
}

export type PendingArchiveConfirmation =
  | {
      readonly mode: "guarded_hide";
      readonly isUndo?: boolean;
      readonly nodeId: string;
      readonly sessionId: string;
      readonly title: string;
      readonly expectedRevision: number;
      readonly nodeEpoch: string | undefined;
      readonly warningMessage: string;
      readonly warningSignature: string;
    }
  | {
      readonly mode: "legacy_restore";
      readonly nodeId: string;
      readonly sessionId: string;
      readonly title: string;
      readonly nodeEpoch: string | undefined;
    };

export interface ArchiveConfirmationEnv extends ArchiveConnectionEnv {
  readonly summary: SessionSummary | undefined;
  readonly currentEpoch: string | undefined;
}

export interface ArchiveUndoTarget {
  readonly nodeId: string;
  readonly sessionId: string;
  readonly title: string;
  readonly undoAction: ArchiveAction;
  readonly expectedRevision: number;
  readonly nodeEpoch: string | undefined;
  readonly undoRequiresConfirmation?: boolean;
}

export type ArchiveUndoPlan =
  | { readonly kind: "send" }
  | {
      readonly kind: "confirm";
      readonly pending: PendingArchiveConfirmation;
      readonly message: string;
    }
  | { readonly kind: "fail"; readonly failure: ClassifiedArchiveError };

export type PreparedArchiveRequest =
  | {
      readonly kind: "ready";
      readonly live: SessionSummary;
      readonly nodeEpoch: string | undefined;
    }
  | {
      readonly kind: "blocked";
      readonly status: "blocked" | "reconciling";
      readonly message: string;
    }
  | { readonly kind: "fail"; readonly failure: ClassifiedArchiveError };

export type GuardedArchiveValidation =
  | { readonly ok: true; readonly archiveRevision: number }
  | { readonly ok: false; readonly reason: string };

function lowerFirst(text: string): string {
  return text ? text[0].toLowerCase() + text.slice(1) : text;
}

function connectionBlockToError(
  block: ArchiveConnectionBlock,
  context: "confirm" | "undo",
): ClassifiedArchiveError {
  if (block.code === "epoch") {
    return {
      kind: "epoch",
      message:
        context === "confirm"
          ? `${block.message}. Закройте окно и проверьте актуальное состояние задачи.`
          : `Не удалось отменить: ${lowerFirst(block.message)}. Запрошена актуальная сводка.`,
      shouldReconcile: true,
    };
  }
  return {
    kind: "offline",
    message:
      context === "confirm"
        ? `${block.message}.`
        : `Не удалось отменить: ${lowerFirst(block.message)}.`,
    shouldReconcile: false,
  };
}

/**
 * Validates connection freshness, live summary presence, direction, revision,
 * and protocol compatibility in one pass before `requestArchive` / `requestRestore`.
 * Never allows a modern-node item to silently downgrade to legacy protocol.
 */
export function prepareArchiveRequest(
  action: ArchiveAction,
  item: SessionSummary,
  env: ArchiveConfirmationEnv,
): PreparedArchiveRequest {
  const connectionBlock = getArchiveConnectionBlock(env);
  if (connectionBlock) {
    return {
      kind: "blocked",
      status: connectionBlock.code === "reconciling" ? "reconciling" : "blocked",
      message: connectionBlock.message,
    };
  }

  const live = env.summary;
  if (!live) {
    return {
      kind: "fail",
      failure: {
        kind: "conflict",
        message: "Задача больше не найдена в сводке узла. Запрошена свежая сводка.",
        shouldReconcile: true,
      },
    };
  }

  if (action === "hide" && live.archivedAt) {
    return {
      kind: "fail",
      failure: {
        kind: "conflict",
        message: "Состояние задачи обновилось на узле. Запрошена свежая сводка.",
        shouldReconcile: true,
      },
    };
  }
  if (action === "restore" && !live.archivedAt) {
    return {
      kind: "fail",
      failure: {
        kind: "conflict",
        message: "Задача уже восстановлена из архива. Запрошена свежая сводка.",
        shouldReconcile: true,
      },
    };
  }
  if (
    item.archive !== undefined &&
    (!live.archive || live.archive.revision !== item.archive.revision)
  ) {
    return {
      kind: "fail",
      failure: {
        kind: "conflict",
        message: "Состояние задачи обновилось на узле. Запрошена свежая сводка.",
        shouldReconcile: true,
      },
    };
  }

  if (action === "hide") {
    const block = getArchiveItemBlockReason(live);
    if (block) {
      return { kind: "blocked", status: "blocked", message: block.message };
    }
  }

  return { kind: "ready", live, nodeEpoch: env.currentEpoch };
}

export function evaluatePendingConfirmInvalidation(
  pending: PendingArchiveConfirmation,
  env: ArchiveConfirmationEnv,
): ClassifiedArchiveError | null {
  const { summary } = env;
  if (!summary) {
    return {
      kind: "conflict",
      message: "Задача больше не найдена в сводке узла.",
      shouldReconcile: true,
    };
  }
  const connectionBlock = getArchiveConnectionBlock(env, pending.nodeEpoch);
  if (connectionBlock) {
    return connectionBlockToError(connectionBlock, "confirm");
  }

  if (pending.mode === "legacy_restore") {
    return summary.archivedAt
      ? null
      : {
          kind: "conflict",
          message: "Задача уже восстановлена из архива.",
          shouldReconcile: true,
        };
  }

  if (!summary.archive) {
    return {
      kind: "conflict",
      message: "Узел не поддерживает безопасное архивирование с проверкой версии.",
      shouldReconcile: true,
    };
  }

  // When undo-of-restore opens before the WS delta for the post-restore revision
  // arrives, wait for the summary to catch up rather than misreporting a conflict.
  if (pending.isUndo && summary.archive.revision < pending.expectedRevision) {
    return {
      kind: "conflict",
      message: "Ожидается обновление сводки узла после восстановления.",
      shouldReconcile: false,
    };
  }

  if (summary.archivedAt) {
    return {
      kind: "conflict",
      message: "Задача уже перенесена в архив.",
      shouldReconcile: true,
    };
  }

  const block = getArchiveItemBlockReason(summary);
  if (block) {
    return {
      kind: "conflict",
      message: `Состояние задачи изменилось: ${block.message.toLowerCase()}.`,
      shouldReconcile: true,
    };
  }

  if (summary.archive.revision !== pending.expectedRevision) {
    return {
      kind: "conflict",
      message:
        "Состояние задачи обновилось на узле. Проверьте актуальную версию перед скрытием.",
      shouldReconcile: true,
    };
  }

  const currentWarning = getArchiveWarningInfo(summary);
  if (
    !currentWarning.requiresConfirmation ||
    currentWarning.signature !== pending.warningSignature
  ) {
    return {
      kind: "conflict",
      message:
        "Условия предупреждения изменились. Проверьте актуальное состояние задачи.",
      shouldReconcile: true,
    };
  }

  return null;
}

export function planArchiveUndo(
  target: ArchiveUndoTarget,
  env: ArchiveConfirmationEnv,
): ArchiveUndoPlan {
  const connectionBlock = getArchiveConnectionBlock(env, target.nodeEpoch);
  if (connectionBlock) {
    return {
      kind: "fail",
      failure: connectionBlockToError(connectionBlock, "undo"),
    };
  }

  const summary = env.summary;
  if (!summary || !summary.archive) {
    return {
      kind: "fail",
      failure: {
        kind: "conflict",
        message:
          "Не удалось отменить: сводка задачи устарела. Запрошена свежая сводка.",
        shouldReconcile: true,
      },
    };
  }

  if (summary.archive.revision > target.expectedRevision) {
    return {
      kind: "fail",
      failure: {
        kind: "conflict",
        message:
          "Не удалось отменить: в задаче появилась новая активность или изменилась версия. Запрошена свежая сводка.",
        shouldReconcile: true,
      },
    };
  }

  if (target.undoAction === "restore") {
    if (
      summary.archive.revision === target.expectedRevision &&
      !summary.archivedAt
    ) {
      return {
        kind: "fail",
        failure: {
          kind: "conflict",
          message: "Задача уже восстановлена из архива. Запрошена свежая сводка.",
          shouldReconcile: true,
        },
      };
    }
    return { kind: "send" };
  }

  if (summary.archive.revision === target.expectedRevision) {
    if (summary.archivedAt) {
      return {
        kind: "fail",
        failure: {
          kind: "conflict",
          message: "Задача уже перенесена в архив. Запрошена свежая сводка.",
          shouldReconcile: true,
        },
      };
    }
    const block = getArchiveItemBlockReason(summary);
    if (block) {
      return {
        kind: "fail",
        failure: {
          kind: "conflict",
          message: `Не удалось отменить: ${block.message.toLowerCase()}. Запрошена свежая сводка.`,
          shouldReconcile: true,
        },
      };
    }
  }

  const warning = getArchiveWarningInfo(summary);
  const delayedSnapshot = summary.archive.revision < target.expectedRevision;
  if (
    warning.requiresConfirmation ||
    (delayedSnapshot && Boolean(target.undoRequiresConfirmation))
  ) {
    const warningMessage =
      warning.message ||
      "В задаче есть неразобранное состояние очереди или доставки. После скрытия оно сохранится до сверки.";
    return {
      kind: "confirm",
      message: warningMessage,
      pending: {
        mode: "guarded_hide",
        isUndo: true,
        nodeId: target.nodeId,
        sessionId: target.sessionId,
        title: summary.title || target.title,
        expectedRevision: target.expectedRevision,
        nodeEpoch: target.nodeEpoch,
        warningMessage,
        warningSignature: warning.signature,
      },
    };
  }

  return { kind: "send" };
}

export function classifyArchivePatchError(
  err: unknown,
  isUndo: boolean,
): ClassifiedArchiveError {
  const apiErr = err instanceof ApiError ? err : null;
  if (apiErr?.isConflict) {
    return {
      kind: "conflict",
      message: isUndo
        ? "Не удалось отменить: в задаче появилась новая активность или изменилась версия. Запрошена свежая сводка."
        : "Конфликт версии: состояние задачи изменилось на узле. Сверяем актуальную сводку перед повторной попыткой.",
      shouldReconcile: true,
    };
  }
  if (apiErr?.isUncertain) {
    return {
      kind: "uncertain",
      message:
        "Ответ от узла потерян — исход операции неизвестен. Запрошена свежая сводка без автоматического повтора.",
      shouldReconcile: true,
    };
  }
  if (apiErr?.isNodeOffline) {
    return {
      kind: "offline",
      message: "Узел не в сети. Повторите после восстановления связи.",
      shouldReconcile: false,
    };
  }
  return {
    kind: "error",
    message:
      err instanceof Error && err.message
        ? err.message
        : "Не удалось изменить состояние архива.",
    shouldReconcile: false,
  };
}

export function validateGuardedArchiveResponse(
  response: Pick<Session, "id" | "archiveRevision" | "archivedAt">,
  action: ArchiveAction,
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
