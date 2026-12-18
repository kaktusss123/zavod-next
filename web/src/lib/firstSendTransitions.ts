import type { AttachmentRef } from "../gen/client.js";
import { ApiError, isUncertainWriteError } from "./api.js";
import {
  PAYLOAD_TOO_LARGE_INPUT_MESSAGE,
  PAYLOAD_TOO_LARGE_UPLOAD_MESSAGE,
} from "./attachmentBudget.js";
import {
  isNonEmptyString,
  type ValidatedCreateSessionResponse,
  type ValidatedSubmitInputResponse,
} from "./firstSendApi.js";
import type {
  ClassifiedFirstSendError,
  ConflictReason,
  FirstSendAttempt,
  FirstSendErrorContext,
  FirstSendFile,
  FirstSendFileStatus,
  FirstSendInputState,
  FirstSendIssue,
  FirstSendKeyConflict,
  FrozenPendingInput,
} from "./firstSendState.js";

export const INTEGRITY_CONFLICT_MESSAGE =
  "Проверка файла на машине не пройдена. Копия могла остаться в сессии. Уберите вложение или загрузите файл заново.";

export function createConflictBlockedMessage(conflict: FirstSendKeyConflict): string {
  if (conflict === "confirmed") {
    return "Ключ уже занят другим запросом. Нажмите «Начать заново». Текст в поле останется.";
  }
  return "Машина вернула конфликт (409). Повторите отправку с тем же ключом или нажмите «Начать заново». Текст в поле останется.";
}

export function readConflictReason(err: ApiError): ConflictReason | null {
  if (err.status !== 409 || err.code !== "conflict") return null;
  const reason = err.details?.reason;
  if (
    reason === "session_busy" ||
    reason === "idempotency_key_conflict" ||
    reason === "worktree_branch_busy"
  ) {
    return reason;
  }
  return null;
}

/**
 * Monotonically promotes a key-conflict marker (`null -> opaque -> confirmed`)
 * across both create and input 409 responses while ignoring non-key conflicts.
 */
export function nextKeyConflict(
  prev: FirstSendKeyConflict | null | undefined,
  classified: ClassifiedFirstSendError,
): FirstSendKeyConflict | null {
  if (classified.conflictReason === "idempotency_key_conflict") return "confirmed";
  if (
    classified.isConflict &&
    classified.conflictReason !== "session_busy" &&
    classified.conflictReason !== "worktree_branch_busy"
  ) {
    return prev === "confirmed" ? "confirmed" : "opaque";
  }
  return prev ?? null;
}

/**
 * Classifies errors into concise Russian diagnostics without exposing raw server
 * text or private paths. For writes, 5xx/404/408/proxy/network/invalid_response
 * never prove rejection. Both 403 and 409 on uploads indicate integrity conflicts.
 */
export function classifyFirstSendError(
  err: unknown,
  context: FirstSendErrorContext,
  hadPriorUncertainty = false,
): ClassifiedFirstSendError {
  const apiErr =
    err instanceof ApiError
      ? err
      : new ApiError(0, "network_error", "Connection lost");

  const isWrite =
    context === "create" || context === "upload" || context === "input";
  const isIntegrityConflict =
    (context === "upload" || context === "upload_reconcile") &&
    (apiErr.isForbidden || apiErr.isConflict);
  const conflictReason = isIntegrityConflict ? null : readConflictReason(apiErr);
  const isCatalogPending = apiErr.code === "node_catalog_pending";
  const isIntakeUnsupported = apiErr.code === "node_intake_unsupported";
  const isUncertain =
    !isCatalogPending &&
    !isIntakeUnsupported &&
    (apiErr.isUncertain ||
      (isWrite &&
        (isUncertainWriteError(apiErr) ||
          apiErr.status === 404 ||
          apiErr.isNodeOffline)));

  let message: string;
  if (isIntegrityConflict) {
    message = INTEGRITY_CONFLICT_MESSAGE;
  } else if (isIntakeUnsupported) {
    message =
      "Выбранная машина не поддерживает защищённый приём команд — доступен только просмотр.";
  } else if (isCatalogPending) {
    message = hadPriorUncertainty
      ? "Сведения о выбранной машине ещё не получены. Исход прежней отправки остаётся неизвестным — повторите после загрузки списка машин."
      : isWrite
        ? "Сведения о выбранной машине ещё не получены. Сообщение не отправлено."
        : "Сведения о выбранной машине ещё не получены. Повторите проверку после загрузки списка машин.";
  } else if (apiErr.isNodeOffline) {
    message = isWrite
      ? "Машина пропала из сети во время отправки. Текст сохранён, повторите после возвращения связи."
      : "Машина не в сети. Повторите проверку после возвращения связи.";
  } else if (apiErr.code === "invalid_response") {
    message = "Получен некорректный ответ сервера, результат неизвестен. Повторите попытку или проверьте сверку команд.";
  } else if (apiErr.status === 408 || apiErr.status === 504) {
    message = "Истекло время ожидания ответа, результат неизвестен. Повторите попытку или проверьте сверку команд.";
  } else if (isUncertain) {
    message = "Ответ не получен, результат неизвестен. Повторите попытку или проверьте сверку команд.";
  } else if (apiErr.isConflict) {
    if (context === "input") {
      if (conflictReason === "session_busy") {
        message = hadPriorUncertainty
          ? "Сессия сейчас занята. Исход прежней отправки остаётся неизвестным — повторите с тем же ключом после освобождения."
          : "Сессия сейчас занята другим ходом. Текст и вложения сохранены — дождитесь освобождения и нажмите «Продолжить в сессии».";
      } else if (conflictReason === "idempotency_key_conflict") {
        message = "Этот ключ отправки уже принят машиной с другим содержимым. Текущий текст остался локально.";
      } else {
        message = "Машина вернула конфликт (409), причина не уточнена: сессия может быть занята или ключ уже использован. Повторите с тем же ключом или откройте сессию.";
      }
    } else if (context === "create") {
      if (conflictReason === "worktree_branch_busy") {
        message =
          "Ветка уже открыта в другом worktree. Укажите другое имя ветки и повторите запуск.";
      } else {
        message = createConflictBlockedMessage(
          conflictReason === "idempotency_key_conflict" ? "confirmed" : "opaque",
        );
      }
    } else {
      message = "Машина вернула конфликт (409). Проверьте состояние сессии перед повтором.";
    }
  } else if (apiErr.code === "payload_too_large") {
    message =
      context === "upload"
        ? PAYLOAD_TOO_LARGE_UPLOAD_MESSAGE
        : PAYLOAD_TOO_LARGE_INPUT_MESSAGE;
  } else if (apiErr.isNotFound) {
    message =
      context === "upload_reconcile"
        ? "Подтверждение пока не найдено. Запрос ещё может дойти до машины."
        : "Ресурс не найден на машине.";
  } else if (apiErr.isForbidden) {
    message = "Операция отклонена проверкой на машине.";
  } else if (apiErr.code === "unauthorized") {
    message = "Для обращения к машине нужна авторизация.";
  } else if (apiErr.code === "bad_request") {
    message =
      context === "upload_reconcile" || context === "known_projects"
        ? "Машина отклонила запрос."
        : context === "create"
          ? "Машина отклонила запуск. Проверьте выбранные проекты и настройки."
          : "Машина отклонила запрос из-за некорректных параметров.";
  } else {
    message = "Операция отклонена машиной.";
  }

  return {
    issue: {
      code: apiErr.code,
      message,
      ...(conflictReason ? { conflictReason } : {}),
    },
    isUncertain,
    isConflict: apiErr.isConflict,
    conflictReason,
    isNotFound: apiErr.isNotFound,
    isIntegrityConflict,
  };
}

export function resolveUploadFailureStatus(
  prevStatus: FirstSendFileStatus,
  classified: ClassifiedFirstSendError,
): FirstSendFileStatus {
  if (classified.isIntegrityConflict) return "integrity_conflict";
  if (prevStatus === "uncertain" || classified.isUncertain) {
    return "uncertain";
  }
  return "failed";
}

export function acceptedDeliveryIssue(
  deliveryState: "dispatching" | "not_sent" | "uncertain" | null,
): FirstSendIssue | null {
  if (deliveryState === "not_sent") {
    return {
      code: "policy",
      message:
        "Сообщение не принято. Проверьте сессию и текст, затем отправьте новую попытку.",
    };
  }
  if (deliveryState === "uncertain") {
    return {
      code: "peer_outcome_uncertain",
      message:
        "Исход отправки по квитанции неизвестен. Откройте сессию и сверьте ленту перед новым действием.",
    };
  }
  return null;
}

export function findContinuationBlocker(
  attempt: FirstSendAttempt,
  files: readonly FirstSendFile[],
): string | null {
  if (attempt.reconciliationState === "pending" || attempt.reconciliationState === "checking") {
    return "Проверяем состояние прежней попытки на машине…";
  }
  if (attempt.reconciliationState === "needs_choice") {
    return (
      attempt.issue?.message ??
      "Не удалось подтвердить прежнюю попытку запуска. Повторите проверку или нажмите «Начать заново»."
    );
  }
  if (attempt.sessionId === null && attempt.createRequest === null) {
    return (
      attempt.issue?.message ??
      "Сессия не подтверждена на машине. Повторное создание после перезагрузки заблокировано — проверьте статус или нажмите «Начать заново»."
    );
  }
  if (attempt.sessionId === null && attempt.createConflict === "confirmed") {
    return createConflictBlockedMessage("confirmed");
  }
  if (
    attempt.input.kind === "accepted" &&
    attempt.input.deliveryState !== "not_sent"
  ) {
    return "Сообщение уже принято машиной. Откройте сессию для проверки доставки.";
  }
  if (attempt.input.kind === "uncertain" && attempt.input.pending === null) {
    return (
      attempt.issue?.message ??
      "Этот ключ отправки уже принят машиной с другим содержимым. Откройте сессию или нажмите «Начать заново»."
    );
  }
  for (const item of files) {
    if (item.status === "removed" || item.status === "accepted") continue;
    if (item.status === "integrity_conflict") {
      return item.issue?.message ?? INTEGRITY_CONFLICT_MESSAGE;
    }
    if (item.status === "needs_node_confirmation") {
      return "Подтвердите отправку выбранных файлов для текущей машины.";
    }
    if (item.file === null) {
      return "Отсутствует локальный файл для загрузки. Выберите файл заново или уберите его.";
    }
  }
  return null;
}

export function assertCreateSessionResponse(
  res: ValidatedCreateSessionResponse,
  expectedCommandId: string,
): string {
  if (res.commandId !== expectedCommandId || !isNonEmptyString(res.session?.id)) {
    throw new ApiError(200, "invalid_response", "Mismatched createSession response");
  }
  return res.session.id;
}

export function assertUploadResponse(
  ref: AttachmentRef | null | undefined,
  attachmentId: string,
): AttachmentRef {
  if (!isNonEmptyString(ref?.id) || ref.id !== attachmentId) {
    throw new ApiError(200, "invalid_response", "Mismatched attachmentId");
  }
  return ref;
}

export function assertSubmitInputResponse(
  res: ValidatedSubmitInputResponse,
  expectedCommandId: string,
): void {
  if (
    res.commandId !== expectedCommandId ||
    res.mode !== "send" ||
    res.accepted !== true ||
    (res.deliveryState !== undefined && !isNonEmptyString(res.deliveryAttemptId))
  ) {
    throw new ApiError(200, "invalid_response", "Invalid submitInput response");
  }
}

export function applyCreateFailure(
  cur: FirstSendAttempt,
  err: unknown,
): {
  readonly nextAttempt: FirstSendAttempt | null;
  readonly reason: string;
} {
  const classified = classifyFirstSendError(err, "create", cur.createUncertain);
  const nextCreateConflict = nextKeyConflict(cur.createConflict, classified);
  const isBusyBranchConflict =
    classified.conflictReason === "worktree_branch_busy";
  if (
    cur.createUncertain ||
    cur.createConflict !== null ||
    classified.isUncertain ||
    (classified.isConflict && !isBusyBranchConflict)
  ) {
    return {
      nextAttempt: {
        ...cur,
        createUncertain: true,
        createConflict: nextCreateConflict,
        issue: classified.issue,
      },
      reason: classified.issue.message,
    };
  }
  return {
    nextAttempt: null,
    reason: classified.issue.message,
  };
}

export function applyUploadFailure(
  prevStatus: FirstSendFile["status"],
  err: unknown,
): {
  readonly patch: Partial<FirstSendFile>;
  readonly reason: string;
} {
  const classified = classifyFirstSendError(err, "upload");
  const nextStatus = resolveUploadFailureStatus(prevStatus, classified);
  return {
    patch: {
      status: nextStatus,
      ref: null,
      issue: classified.issue,
    },
    reason: classified.issue.message,
  };
}

export function applyInputFailure(
  cur: FirstSendAttempt,
  prevInput: FirstSendInputState,
  pending: FrozenPendingInput,
  err: unknown,
): {
  readonly nextAttempt: FirstSendAttempt;
  readonly reason: string;
} {
  const hadPriorUncertainty = prevInput.kind === "uncertain";
  const prevConflict = prevInput.kind === "uncertain" ? prevInput.conflict : undefined;
  const classified = classifyFirstSendError(err, "input", hadPriorUncertainty);
  const isReliableBusyRejection =
    !hadPriorUncertainty && classified.conflictReason === "session_busy";
  const keepUncertain =
    hadPriorUncertainty ||
    classified.isUncertain ||
    (classified.isConflict && !isReliableBusyRejection);
  const nextInputConflict = nextKeyConflict(prevConflict, classified);
  const clearPending = nextInputConflict === "confirmed";

  return {
    nextAttempt: {
      ...cur,
      input: keepUncertain
        ? {
            kind: "uncertain",
            commandId: pending.commandId,
            pending: clearPending ? null : pending,
            ...(nextInputConflict ? { conflict: nextInputConflict } : {}),
          }
        : { kind: "rejected" },
      issue: classified.issue,
    },
    reason: classified.issue.message,
  };
}
