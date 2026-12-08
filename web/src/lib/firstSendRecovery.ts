import { ApiError } from "./api.js";
import type {
  FirstSendKeyConflict,
  FirstSendPersistedUploadRecord,
  FirstSendPersistedUploadState,
  FirstSendRecoveryRecord,
} from "./firstSendRecoveryStorage.js";
import type {
  ClassifiedFirstSendError,
  ConflictReason,
  FirstSendAttempt,
  FirstSendDraft,
  FirstSendErrorContext,
  FirstSendFile,
  FirstSendFileStatus,
  FirstSendInputState,
  FirstSendIssue,
} from "./firstSendState.js";

export const INTEGRITY_CONFLICT_MESSAGE =
  "Проверка файла на машине не пройдена. Копия могла остаться в сессии. Уберите вложение или загрузите файл заново.";

export const LEGACY_UNCERTAIN_MESSAGE =
  "Ответ на загрузку не получен, а эта машина не проверяет статус файла. Копия могла остаться в сессии. Уберите вложение или загрузите файл заново.";

export const RECOVERY_DOWNGRADED_UPLOAD_REASON =
  "Эта машина больше не поддерживает проверку загрузки по ID. Повтор через обычную загрузку заблокирован, чтобы не создать дубликат. Дождитесь возврата поддержки, уберите вложение или начните заново.";

export const REATTACHED_RECONCILE_MESSAGE =
  "Сверка не проверяет содержимое повторно выбранного файла. Нажмите «Продолжить в сессии» для проверки или уберите вложение (копия может остаться в сессии).";

export const REATTACHED_RELOAD_MESSAGE =
  "Содержимое повторно выбранного файла не подтверждено на машине. Выберите файл заново и нажмите «Продолжить в сессии» для проверки или уберите вложение (копия может остаться в сессии).";

export function createConflictBlockedMessage(
  conflict: FirstSendKeyConflict,
  canRetryIdentical: boolean,
): string {
  if (conflict === "confirmed") {
    return "Ключ уже занят другим запросом, поэтому привязка по квитанции отключена. Нажмите «Начать заново». Текст в поле останется.";
  }
  return canRetryIdentical
    ? "Привязка по квитанции отключена (409). Повторите отправку с тем же ключом или нажмите «Начать заново». Текст в поле останется."
    : "Параметры запуска не сохранились после перезагрузки, привязка по квитанции отключена. Нажмите «Начать заново». Текст в поле останется.";
}

export function readConflictReason(err: ApiError): ConflictReason | null {
  if (err.status !== 409 || err.code !== "conflict") return null;
  const reason = err.details?.reason;
  if (reason === "session_busy" || reason === "idempotency_key_conflict") {
    return reason;
  }
  return null;
}

/**
 * Monotonically promotes a key-conflict marker (`null -> opaque -> confirmed`)
 * across both create and input 409 responses while ignoring `session_busy`.
 */
export function nextKeyConflict(
  prev: FirstSendKeyConflict | null | undefined,
  classified: ClassifiedFirstSendError,
): FirstSendKeyConflict | null {
  if (classified.conflictReason === "idempotency_key_conflict") return "confirmed";
  if (classified.isConflict && classified.conflictReason !== "session_busy") {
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
  supportsRecovery = true,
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
  const isUncertain =
    !isCatalogPending &&
    (apiErr.isUncertain ||
      (isWrite &&
        (apiErr.status === 0 ||
          apiErr.status === 404 ||
          apiErr.status === 408 ||
          apiErr.status >= 500 ||
          apiErr.code === "internal_error" ||
          apiErr.code === "node_offline")));

  let message: string;
  if (isIntegrityConflict) {
    message = INTEGRITY_CONFLICT_MESSAGE;
  } else if (isCatalogPending) {
    message = hadPriorUncertainty
      ? "Сведения о выбранной машине ещё не получены. Исход прежней отправки остаётся неизвестным — повторите после загрузки списка машин."
      : isWrite
        ? "Сведения о выбранной машине ещё не получены. Сообщение не отправлено."
        : "Сведения о выбранной машине ещё не получены. Повторите проверку после загрузки списка машин.";
  } else if (apiErr.isNodeOffline) {
    message = isWrite
      ? supportsRecovery
        ? "Машина пропала из сети во время отправки. Текст сохранён, нажмите «Сверить» после возвращения связи."
        : "Машина пропала из сети во время отправки. Текст сохранён, проверьте сессии после возвращения связи."
      : "Машина не в сети. Повторите проверку после возвращения связи.";
  } else if (apiErr.code === "invalid_response") {
    message = supportsRecovery
      ? "Получен некорректный ответ сервера, результат неизвестен. Нажмите «Сверить» перед повтором."
      : "Получен некорректный ответ сервера, результат неизвестен. Проверьте сессии перед новым действием.";
  } else if (apiErr.status === 408 || apiErr.status === 504) {
    message = supportsRecovery
      ? "Истекло время ожидания ответа, результат неизвестен. Нажмите «Сверить» перед повтором."
      : "Истекло время ожидания ответа, результат неизвестен. Проверьте сессии перед новым действием.";
  } else if (isUncertain) {
    message =
      context === "upload" && !supportsRecovery
        ? LEGACY_UNCERTAIN_MESSAGE
        : supportsRecovery
          ? "Ответ не получен, результат неизвестен. Нажмите «Сверить» перед повтором."
          : "Ответ не получен, результат неизвестен. Проверьте сессии перед новым действием.";
  } else if (apiErr.isConflict) {
    if (context === "input") {
      if (conflictReason === "session_busy") {
        message = hadPriorUncertainty
          ? supportsRecovery
            ? "Сессия сейчас занята. Исход прежней отправки остаётся неизвестным — нажмите «Сверить» или повторите с тем же ключом после освобождения."
            : "Сессия сейчас занята. Исход прежней отправки остаётся неизвестным — откройте сессию и проверьте переписку."
          : "Сессия сейчас занята другим ходом. Текст и вложения сохранены — дождитесь освобождения и нажмите «Продолжить в сессии».";
      } else if (conflictReason === "idempotency_key_conflict") {
        message = supportsRecovery
          ? "Этот ключ отправки уже принят машиной с другим содержимым. Текущий текст остался локально, нажмите «Сверить»."
          : "Этот ключ отправки уже принят машиной с другим содержимым. Текущий текст остался локально, откройте сессию и проверьте переписку.";
      } else {
        message = supportsRecovery
          ? "Машина вернула конфликт (409), причина не уточнена: сессия может быть занята или ключ уже использован. Нажмите «Сверить» или повторите с тем же ключом."
          : "Машина вернула конфликт (409), причина не уточнена: сессия может быть занята или ключ уже использован. Откройте сессию для проверки или повторите с тем же ключом.";
      }
    } else if (context === "create") {
      message = createConflictBlockedMessage(
        conflictReason === "idempotency_key_conflict" ? "confirmed" : "opaque",
        conflictReason !== "idempotency_key_conflict",
      );
    } else {
      message = supportsRecovery
        ? "Машина вернула конфликт (409). Нажмите «Сверить» перед повтором."
        : "Машина вернула конфликт (409). Проверьте состояние сессии перед повтором.";
    }
  } else if (apiErr.code === "payload_too_large") {
    message =
      context === "upload"
        ? "Файл превышает допустимый размер на машине."
        : "Сообщение или вложения превышают допустимый размер.";
  } else if (apiErr.isNotFound) {
    message =
      context === "reconcile" || context === "upload_reconcile"
        ? "Подтверждение пока не найдено. Запрос ещё может дойти до машины."
        : "Ресурс не найден на машине.";
  } else if (apiErr.isForbidden) {
    message = "Операция отклонена проверкой на машине.";
  } else if (apiErr.code === "unauthorized") {
    message = "Для обращения к машине нужна авторизация.";
  } else if (apiErr.code === "bad_request") {
    message =
      context === "reconcile" ||
      context === "upload_reconcile" ||
      context === "known_projects"
        ? "Машина отклонила запрос или не поддерживает эту проверку."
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
      ...(apiErr.isNotFound &&
      (context === "reconcile" || context === "upload_reconcile")
        ? { notFoundOnReconcile: true }
        : {}),
      ...(conflictReason ? { conflictReason } : {}),
    },
    isUncertain,
    isConflict: apiErr.isConflict,
    conflictReason,
    isNotFound: apiErr.isNotFound,
    isIntegrityConflict,
  };
}

function hydrateUploadRecord(
  upload: FirstSendPersistedUploadRecord,
  supportsRecovery: boolean,
): FirstSendFile {
  const base = { attachmentId: upload.attachmentId, file: null, ref: null };
  switch (upload.state) {
    case "removed":
      return { ...base, status: "removed", issue: null };
    case "accepted":
      return { ...base, status: "accepted", issue: null };
    case "integrity_conflict":
      return {
        ...base,
        status: "integrity_conflict",
        issue: { code: "conflict", message: INTEGRITY_CONFLICT_MESSAGE },
      };
    case "reattached_uncertain":
      return supportsRecovery
        ? {
            ...base,
            status: "uncertain",
            reattached: true,
            issue: { code: "policy", message: REATTACHED_RELOAD_MESSAGE },
          }
        : {
            ...base,
            status: "legacy_uncertain",
            issue: { code: "peer_outcome_uncertain", message: LEGACY_UNCERTAIN_MESSAGE },
          };
    case "uncertain":
      return supportsRecovery
        ? { ...base, status: "uncertain", issue: null }
        : {
            ...base,
            status: "legacy_uncertain",
            issue: { code: "peer_outcome_uncertain", message: LEGACY_UNCERTAIN_MESSAGE },
          };
    case "pending":
      return { ...base, status: "missing_after_reload", issue: null };
  }
}

function toPersistedUploadState(item: FirstSendFile): FirstSendPersistedUploadState {
  if (item.status === "removed") return "removed";
  if (item.status === "accepted") return "accepted";
  if (item.status === "integrity_conflict") return "integrity_conflict";
  if (
    item.status === "uploading" ||
    item.status === "uncertain" ||
    item.status === "legacy_uncertain"
  ) {
    return item.reattached ? "reattached_uncertain" : "uncertain";
  }
  return "pending";
}

export function hydrateFromRecoveryRecord(record: FirstSendRecoveryRecord): {
  readonly files: FirstSendFile[];
  readonly attempt: FirstSendAttempt;
  readonly notice: string;
} {
  const files: FirstSendFile[] = record.uploads.map((upload) =>
    hydrateUploadRecord(upload, record.supportsRecovery),
  );

  const input: FirstSendInputState =
    record.inputCommandId === null
      ? { kind: "idle" }
      : record.inputAccepted
        ? {
            kind: "accepted",
            commandId: record.inputCommandId,
            deliveryAttemptId: null,
            deliveryState: null,
            sentText: null,
          }
        : { kind: "uncertain", commandId: record.inputCommandId, pending: null };

  const createConflict =
    record.sessionId === null ? (record.createConflict ?? null) : null;

  const attempt: FirstSendAttempt = {
    nodeId: record.nodeId,
    supportsRecovery: record.supportsRecovery,
    createCommandId: record.createCommandId,
    createRequest: null,
    fromStorage: true,
    sessionId: record.sessionId,
    createUncertain: record.sessionId === null,
    createConflict,
    input,
    issue: null,
  };

  let notice: string;
  if (record.sessionId === null) {
    if (createConflict !== null) {
      notice = createConflictBlockedMessage(createConflict, false);
    } else {
      notice = record.supportsRecovery
        ? "Создание сессии не подтверждено, текст не сохранился после перезагрузки. Нажмите «Сверить»."
        : "Создание сессии не подтверждено. Эта машина не поддерживает сверку, проверьте существующие сессии.";
    }
  } else if (record.inputCommandId !== null && record.inputAccepted) {
    notice = record.supportsRecovery
      ? "Сообщение принято машиной, осталось проверить доставку исполнителю."
      : "Сообщение принято машиной. Откройте сессию, чтобы проверить доставку.";
  } else if (record.inputCommandId !== null) {
    notice = record.supportsRecovery
      ? "Ответ на отправку не получен, текст не сохранился после перезагрузки. Нажмите «Сверить» или введите текст заново."
      : "Ответ на отправку не получен, текст не сохранился после перезагрузки. Откройте сессию и проверьте переписку.";
  } else if (files.some((f) => f.status !== "removed")) {
    notice = record.supportsRecovery
      ? "Сессия уже создана. Сверьте или выберите файлы заново и введите сообщение."
      : "Сессия уже создана. Проверьте вложения, выберите недостающие файлы и введите сообщение.";
  } else {
    notice = "Сессия уже создана. Введите сообщение и продолжите отправку.";
  }

  return { files, attempt, notice };
}

export function buildRecoveryRecord(
  attempt: FirstSendAttempt,
  files: readonly FirstSendFile[],
): FirstSendRecoveryRecord {
  const uploads = files.map((item) => ({
    attachmentId: item.attachmentId,
    state: toPersistedUploadState(item),
  }));

  const inputCommandId =
    attempt.input.kind === "uncertain" ||
    (attempt.input.kind === "accepted" &&
      attempt.input.deliveryState !== "not_sent")
      ? attempt.input.commandId
      : null;

  const inputAccepted =
    attempt.input.kind === "accepted" &&
    attempt.input.deliveryState !== "not_sent";

  return {
    version: 1,
    nodeId: attempt.nodeId,
    supportsRecovery: attempt.supportsRecovery,
    createCommandId: attempt.createCommandId,
    sessionId: attempt.sessionId,
    ...(attempt.sessionId === null && attempt.createConflict !== null
      ? { createConflict: attempt.createConflict }
      : {}),
    uploads,
    inputCommandId,
    inputAccepted,
  };
}

export function findContinuationBlocker(
  attempt: FirstSendAttempt,
  files: readonly FirstSendFile[],
  targetNodeSupportsRecovery = attempt.supportsRecovery,
): string | null {
  const canUseRecovery = attempt.supportsRecovery && targetNodeSupportsRecovery;
  if (
    attempt.sessionId === null &&
    attempt.createConflict !== null &&
    (attempt.createConflict === "confirmed" || attempt.createRequest === null)
  ) {
    return createConflictBlockedMessage(attempt.createConflict, false);
  }
  if (attempt.sessionId === null && attempt.createRequest === null) {
    return canUseRecovery
      ? "Параметры запуска не сохранились после перезагрузки. Нажмите «Сверить» или начните заново."
      : "Параметры запуска не сохранились после перезагрузки. Проверьте существующие сессии или начните заново.";
  }
  if (
    attempt.input.kind === "accepted" &&
    attempt.input.deliveryState !== "not_sent"
  ) {
    return canUseRecovery
      ? "Сообщение уже принято машиной. Нажмите «Сверить» или откройте сессию."
      : "Сообщение уже принято машиной. Откройте сессию для проверки доставки.";
  }
  if (attempt.input.kind === "uncertain" && attempt.input.pending === null) {
    if (
      attempt.input.conflict === "confirmed" ||
      attempt.issue?.conflictReason === "idempotency_key_conflict"
    ) {
      return canUseRecovery
        ? "Этот ключ отправки уже принят машиной с другим содержимым. Нажмите «Сверить», откройте сессию или нажмите «Начать заново»."
        : "Этот ключ отправки уже принят машиной с другим содержимым. Откройте сессию и проверьте переписку или нажмите «Начать заново».";
    }
    return canUseRecovery
      ? "Исход отправки неизвестен, а исходный текст не сохранился. Нажмите «Сверить» или введите текст заново."
      : "Исход отправки неизвестен, а исходный текст не сохранился. Откройте сессию и проверьте переписку.";
  }
  for (const item of files) {
    if (item.status === "removed") continue;
    if (item.status === "accepted") {
      if (item.ref === null) {
        return canUseRecovery
          ? "Не загружены данные уже принятого файла. Нажмите «Сверить»."
          : "Машина сейчас не поддерживает сверку ранее принятого файла. Дождитесь возврата поддержки, уберите вложение или начните заново.";
      }
      continue;
    }
    if (item.status === "integrity_conflict") {
      return item.issue?.message ?? INTEGRITY_CONFLICT_MESSAGE;
    }
    if (item.status === "legacy_uncertain") {
      return "Статус загрузки файла неизвестен, машина не поддерживает сверку. Уберите вложение или загрузите файл заново.";
    }
    if (attempt.supportsRecovery && !canUseRecovery) {
      return RECOVERY_DOWNGRADED_UPLOAD_REASON;
    }
    if (item.status === "uncertain" && item.file === null) {
      return item.reattached
        ? REATTACHED_RELOAD_MESSAGE
        : "Локальный файл незавершённой загрузки потерян после перезагрузки. Нажмите «Сверить», прикрепите тот же файл или уберите вложение.";
    }
    if (item.status === "missing_after_reload") {
      return "Файл потерян после перезагрузки. Выберите его заново или уберите перед отправкой.";
    }
    if (item.status === "needs_node_confirmation") {
      return "Подтвердите отправку выбранных файлов для текущей машины.";
    }
    if (item.file === null) {
      return "Отсутствует локальный файл для загрузки.";
    }
  }
  return null;
}

export function summarizeReconcileUploads(
  files: readonly FirstSendFile[],
): string {
  const active = files.filter((f) => f.status !== "removed");
  if (active.length === 0) {
    return "Сессия найдена. Можно продолжить отправку.";
  }
  if (active.some((f) => f.status === "integrity_conflict")) {
    return "Сессия найдена, но проверка файла не пройдена. Уберите вложение или загрузите файл заново.";
  }
  if (active.some((f) => f.status === "uncertain" && f.reattached)) {
    const missingFile = active.some(
      (f) => f.status === "uncertain" && f.reattached && f.file === null,
    );
    return missingFile
      ? "Сессия найдена, но содержимое повторно выбранного файла не проверено. Выберите файл заново и нажмите «Продолжить в сессии», уберите вложение или начните заново."
      : "Сессия найдена, но содержимое повторно выбранного файла не проверено. Нажмите «Продолжить в сессии» для проверки, уберите вложение или начните заново.";
  }
  if (
    active.some(
      (f) => f.status !== "accepted" || f.ref === null || f.issue !== null,
    )
  ) {
    if (active.some((f) => f.issue && !f.issue.notFoundOnReconcile)) {
      return "Сессия найдена, но не все файлы удалось проверить. Повторите сверку.";
    }
    return "Сессия найдена, но часть файлов на машине не подтверждена. Выберите их заново или уберите.";
  }
  return "Сессия и вложения подтверждены. Можно продолжить отправку.";
}

export function resolveUploadFailureStatus(
  prevStatus: FirstSendFileStatus,
  classified: ClassifiedFirstSendError,
  usePut: boolean,
): FirstSendFileStatus {
  if (classified.isIntegrityConflict) return "integrity_conflict";
  const wasUncertain = prevStatus === "uncertain" || prevStatus === "legacy_uncertain";
  if (wasUncertain || classified.isUncertain) {
    return usePut ? "uncertain" : "legacy_uncertain";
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

export function shouldPreserveLocalDraftOnDelivery(
  knownSentText: string | null,
  draft: FirstSendDraft,
  files: readonly FirstSendFile[],
  fromReconcile: boolean,
): boolean {
  if (!fromReconcile) return false;
  if (knownSentText === null) {
    return (
      draft.text.trim().length > 0 ||
      files.some((f) => f.status !== "removed" && f.file !== null)
    );
  }
  return draft.text !== knownSentText;
}
