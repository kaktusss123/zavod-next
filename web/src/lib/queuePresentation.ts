import type { NodeCursor, QueuedMessage, Session } from "../gen/client.js";
import { ApiError, type ApiErrorCode } from "./api.js";
import type { XRayMessage, XRayTurn } from "./xray.js";

export type QueueOperationKind = "edit" | "delete" | "promote" | "resume";

export interface VisibleQueueItem {
  readonly message: QueuedMessage;
  /**
   * True when an uncertain queue item is already represented in the turn history
   * with the same text, so the queue row exposes status/recovery actions without
   * duplicating the message text.
   */
  readonly suppressDuplicateText: boolean;
}

export interface QueueStatePresentation {
  readonly label: string;
  readonly tone: "neutral" | "running" | "warning" | "uncertain";
  readonly dashed: boolean;
  readonly reason?: string;
  readonly hint?: string;
  readonly canEdit: boolean;
  readonly canDelete: boolean;
  readonly canPromote: boolean;
}

export interface DerivedEditConflict {
  readonly kind:
    | "disappeared"
    | "version_changed"
    | "locked_state"
    | "rejected"
    | "uncertain";
  readonly message: string;
  readonly canRebase: boolean;
}

export interface NormalizedQueueError {
  readonly message: string;
  readonly code: ApiErrorCode;
  readonly isUncertain: boolean;
  readonly isConflict: boolean;
  readonly isNotFound: boolean;
  readonly isPayloadTooLarge: boolean;
  readonly isNodeOffline: boolean;
  readonly isRestartRequired: boolean;
}

export interface ProcessRestartAvailability {
  readonly allowed: boolean;
  readonly reason?: string;
}

export const CONFLICT_REASON_RESTART_REQUIRED = "restart_required";

export const RESTART_REQUIRED_ACTION_MESSAGE =
  "Процесс сессии нужно перезапустить перед новой отправкой или возобновлением очереди. Пауза очереди и текущий ввод сохранятся.";

export const OLD_NODE_QUEUE_LIMITATION =
  "Эта версия узла не поддерживает версионную правку, удаление и перевод записи очереди в уточнение. Просмотр очереди и постановка новых сообщений доступны.";

export const OLD_NODE_GUARDED_RESUME_LIMITATION =
  "Эта версия узла не поддерживает безопасное возобновление очереди. Обновите узел, чтобы снимать паузу.";

export const RESUME_UNCERTAIN_ERROR =
  "Ответ на возобновление очереди потерян. Если с тех пор состояние сессии и очереди не менялось, задержавшаяся команда ещё может снять прежнюю паузу. Более новую остановку она не отменит. Автоматический повтор не выполняется.";

export const RESUME_RECOVERED_UNCERTAIN_ERROR =
  "После перезагрузки осталась неподтверждённая команда возобновления очереди. Если с тех пор состояние сессии и очереди не менялось, она ещё может снять прежнюю паузу. Более новую остановку она не отменит. Автоматический повтор не выполняется.";

export const RESUME_STILL_PAUSED_RECONCILED_ERROR =
  "После сверки очередь всё ещё на прежней паузе. Задержавшаяся команда возобновления ещё может снять её, если состояние не изменится.";

export const RESUME_LEGACY_RECOVERED_UNCERTAIN_ERROR =
  "После перезагрузки осталась неподтверждённая старая команда возобновления очереди без привязки к состоянию. При позднем получении она всё ещё может снять паузу очереди. Автоматический повтор не выполняется.";

export const RESUME_LEGACY_STILL_PAUSED_RECONCILED_ERROR =
  "После сверки очередь всё ещё на паузе. Задержавшаяся старая команда возобновления без привязки к состоянию всё ещё может снять паузу при получении.";

/**
 * Validates that a session subscription cursor satisfies the `ResumeQueueGuardedRequest`
 * contract (`nodeEpoch.length >= 1` and `seq >= 1`).
 */
export function isValidResumeCursor(
  cursor: NodeCursor | null | undefined,
): cursor is NodeCursor {
  return Boolean(
    cursor &&
      typeof cursor.nodeEpoch === "string" &&
      cursor.nodeEpoch.trim().length > 0 &&
      typeof cursor.seq === "number" &&
      Number.isSafeInteger(cursor.seq) &&
      cursor.seq >= 1,
  );
}

/**
 * Checks whether a live owner rejection is a structured 409 `conflict`
 * carrying `details.reason === "restart_required"`.
 * Never inferred from error text, historical turn events, or `sandboxRestartRequired`.
 */
export function isRestartRequiredError(err: unknown): boolean {
  return (
    err instanceof ApiError &&
    err.status === 409 &&
    err.code === "conflict" &&
    err.details?.reason === CONFLICT_REASON_RESTART_REQUIRED
  );
}

/**
 * Verifies that offering a one-click process restart is actually safe and will
 * not unexpectedly interrupt a new active turn.
 */
export function canOfferProcessRestart(
  session: Pick<Session, "status"> | null,
  restarting: boolean,
  canWrite: boolean,
  writeDisabledReason: string | null = null,
): ProcessRestartAvailability {
  if (!session) {
    return { allowed: false, reason: "Сессия не загружена." };
  }
  if (restarting) {
    return { allowed: false, reason: "Перезапуск процесса уже выполняется." };
  }
  if (!canWrite) {
    return {
      allowed: false,
      reason: writeDisabledReason ?? "Перезапуск сейчас недоступен.",
    };
  }
  if (
    session.status === "running" ||
    session.status === "stopping" ||
    session.status === "waiting_input"
  ) {
    return {
      allowed: false,
      reason:
        "Сейчас идёт активный ход. Дождитесь завершения или сначала остановите процесс сессии, чтобы не прервать работу неожиданно.",
    };
  }
  return { allowed: true };
}

function isHistoricalFailedAttempt(msg: XRayMessage): boolean {
  const outcome = msg.delivery?.outcome;
  if (outcome === "not_sent" || outcome === "rejected" || outcome === "failed") {
    return true;
  }
  return msg.deliveryState === "not_sent";
}

function isHistoricalUncertainAttempt(msg: XRayMessage): boolean {
  if (msg.delivery?.outcome === "uncertain" || msg.delivery?.ownerUncertain) {
    return true;
  }
  return msg.deliveryState === "uncertain";
}

/**
 * Ensures at most one visible text entry per queued message version across the
 * feed history and the queue tail, while never hiding uncertain delivery state.
 */
export function deduplicateVisibleQueue(
  queue: readonly QueuedMessage[],
  turns: readonly XRayTurn[],
): VisibleQueueItem[] {
  if (queue.length === 0) return [];

  const latestByQueueId = new Map<string, XRayMessage>();
  for (const turn of turns) {
    for (const userMsg of turn.userMessages) {
      if (!userMsg.queueMessageId) continue;
      const prev = latestByQueueId.get(userMsg.queueMessageId);
      if (!prev || userMsg.seq >= prev.seq) {
        latestByQueueId.set(userMsg.queueMessageId, userMsg);
      }
    }
  }

  const result: VisibleQueueItem[] = [];
  for (const msg of queue) {
    const historyMatch = latestByQueueId.get(msg.id);
    if (
      msg.state === "dispatching" &&
      historyMatch &&
      !isHistoricalFailedAttempt(historyMatch) &&
      historyMatch.text === msg.text
    ) {
      continue;
    }

    const suppressDuplicateText =
      msg.state === "uncertain" &&
      Boolean(
        historyMatch &&
          isHistoricalUncertainAttempt(historyMatch) &&
          historyMatch.text === msg.text,
      );

    result.push({ message: msg, suppressDuplicateText });
  }
  return result;
}

export function describeQueueItemState(
  msg: Pick<QueuedMessage, "state">,
): QueueStatePresentation {
  switch (msg.state) {
    case "queued":
      return {
        label: "В очереди",
        tone: "neutral",
        dashed: true,
        canEdit: true,
        canDelete: true,
        canPromote: true,
      };
    case "paused":
      return {
        label: "На паузе",
        tone: "warning",
        dashed: true,
        canEdit: true,
        canDelete: true,
        canPromote: true,
      };
    case "dispatching":
      return {
        label: "Передаётся…",
        tone: "running",
        dashed: true,
        reason: "Сообщение уже захватывается для передачи. Правка и удаление закрыты.",
        canEdit: false,
        canDelete: false,
        canPromote: false,
      };
    case "blocked":
      return {
        label: "Заблокировано",
        tone: "warning",
        dashed: false,
        reason: "Не прошла проверка вложения.",
        hint: "Скопируйте текст в новое сообщение и загрузите вложения заново, затем уберите эту запись.",
        canEdit: false,
        canDelete: true,
        canPromote: false,
      };
    case "oversized":
      return {
        label: "Превышен размер",
        tone: "warning",
        dashed: false,
        reason: "Сообщение превышает лимит размера запроса.",
        hint: "Сократите текст в этой записи или отправьте новое сообщение с меньшим числом вложений.",
        canEdit: true,
        canDelete: true,
        canPromote: false,
      };
    case "uncertain":
      return {
        label: "Исход неизвестен",
        tone: "uncertain",
        dashed: false,
        reason: "Неизвестно, дошла ли попытка передачи до исполнителя.",
        hint: "Автоматический повтор не выполняется. Сверьте журнал перед удалением или новой отправкой.",
        canEdit: false,
        canDelete: true,
        canPromote: false,
      };
  }
}

/**
 * Derives edit conflict presentation directly from the live queue item without
 * copying actualText or storing duplicate conflict state.
 */
export function describeEditConflict(
  edit: {
    readonly baseVersion: number;
    readonly phase: string;
    readonly error: string | null;
  },
  liveMsg: QueuedMessage | null,
): DerivedEditConflict | null {
  if (edit.phase === "submitting" || edit.phase === "awaiting_sync") {
    return null;
  }
  if (edit.phase === "uncertain") {
    return {
      kind: "uncertain",
      message:
        edit.error ??
        "Ответ на правку потерян до подтверждения. Сверьте состояние очереди — ваш текст сохранён для копирования.",
      canRebase: false,
    };
  }
  if (!liveMsg) {
    return {
      kind: "disappeared",
      message:
        edit.error ??
        "Запись исчезла из очереди (передана или удалена). Скопируйте ваш текст перед закрытием.",
      canRebase: false,
    };
  }
  const editable = describeQueueItemState(liveMsg).canEdit;
  if (liveMsg.version !== edit.baseVersion) {
    return {
      kind: "version_changed",
      message:
        edit.error ??
        `Запись обновилась до v${liveMsg.version} в другом окне. Проверьте фактический текст перед повторным сохранением.`,
      canRebase: editable,
    };
  }
  if (!editable) {
    return {
      kind: "locked_state",
      message:
        liveMsg.state === "dispatching"
          ? "Запись уже захватывается для передачи. Правка закрыта — ваш текст можно скопировать."
          : "Состояние записи больше не допускает правку. Ваш текст можно скопировать.",
      canRebase: false,
    };
  }
  if (edit.phase === "conflict") {
    return {
      kind: "rejected",
      message: edit.error ?? "Правка не применена. Ваш текст сохранён для копирования.",
      canRebase: true,
    };
  }
  return null;
}

function makeQueueError(
  code: ApiErrorCode,
  message: string,
  flags: Partial<
    Pick<
      NormalizedQueueError,
      | "isUncertain"
      | "isConflict"
      | "isNotFound"
      | "isPayloadTooLarge"
      | "isNodeOffline"
      | "isRestartRequired"
    >
  > = {},
): NormalizedQueueError {
  return {
    message,
    code,
    isUncertain: false,
    isConflict: false,
    isNotFound: false,
    isPayloadTooLarge: false,
    isNodeOffline: false,
    isRestartRequired: false,
    ...flags,
  };
}

const UNCERTAIN_BY_OP: Record<QueueOperationKind, string> = {
  edit: "Ответ на правку потерян до подтверждения. Сверьте состояние очереди — ваш текст сохранён для копирования.",
  delete: "Ответ на удаление потерян до подтверждения. Сверьте состояние очереди.",
  promote:
    "Ответ на уточнение потерян до подтверждения. Сверьте историю или повторите тем же ключом.",
  resume: "Ответ на возобновление очереди потерян. Сверьте состояние сессии.",
};

const CONFLICT_BY_OP: Record<QueueOperationKind, string> = {
  edit: "Запись уже изменилась или начала передаваться. Правка не применена; ваш текст сохранён.",
  delete: "Версия записи изменилась или она уже передаётся. Удаление не выполнено.",
  promote: "Ход завершился, сменился или версия записи изменилась. Уточнение не отправлено.",
  resume:
    "Состояние сессии или очереди изменилось — возобновление отменено. Обновляем состояние; если пауза актуальна, нажмите «Возобновить очередь» ещё раз.",
};

const NOT_FOUND_BY_OP: Record<QueueOperationKind, string> = {
  edit: "Запись уже исчезла из очереди (передана или удалена). Ваш текст сохранён.",
  delete: "Запись уже отсутствует в очереди.",
  promote: "Запись уже исчезла из очереди или сессия не найдена.",
  resume: "Сессия не найдена.",
};

export function formatQueueError(
  err: unknown,
  op: QueueOperationKind,
): NormalizedQueueError {
  if (!(err instanceof ApiError)) {
    return makeQueueError(
      "network_error",
      "Связь оборвалась до подтверждения. Сверьте состояние сессии.",
      { isUncertain: true },
    );
  }
  if (isRestartRequiredError(err)) {
    return makeQueueError(err.code, RESTART_REQUIRED_ACTION_MESSAGE, {
      isConflict: err.isConflict,
      isRestartRequired: true,
    });
  }
  if (err.code === "payload_too_large" || err.status === 413) {
    return makeQueueError(
      err.code,
      "Сообщение превышает лимит размера. Сократите текст или уменьшите число вложений.",
      { isPayloadTooLarge: true },
    );
  }
  if (err.isNodeOffline) {
    return makeQueueError(err.code, "Машина не в сети. Действие не выполнено.", {
      isNodeOffline: true,
    });
  }
  if (err.isUncertain) {
    return makeQueueError(err.code, UNCERTAIN_BY_OP[op], { isUncertain: true });
  }
  if (err.isConflict) {
    const reason =
      err.details && typeof err.details.reason === "string"
        ? err.details.reason
        : null;
    return makeQueueError(
      err.code,
      reason === "idempotency_key_conflict"
        ? "Этот ключ уже использован для другой команды."
        : CONFLICT_BY_OP[op],
      { isConflict: true },
    );
  }
  if (err.isNotFound) {
    return makeQueueError(err.code, NOT_FOUND_BY_OP[op], { isNotFound: true });
  }
  if (err.isForbidden) {
    return makeQueueError(err.code, "Операция отклонена проверкой прав на машине.");
  }
  if (err.code === "unauthorized") {
    return makeQueueError(err.code, "Нужна авторизация.");
  }
  return makeQueueError(
    err.code,
    err.message || "Не удалось выполнить операцию с очередью.",
  );
}
