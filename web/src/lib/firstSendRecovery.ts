import { ApiError } from "./api.js";
import type {
  FirstSendPersistedUploadState,
  FirstSendRecoveryRecord,
} from "./firstSendRecoveryStorage.js";
import type {
  ClassifiedFirstSendError,
  FirstSendAttempt,
  FirstSendDraft,
  FirstSendErrorContext,
  FirstSendFile,
  FirstSendFileStatus,
  FirstSendInputState,
  FirstSendIssue,
} from "./firstSendState.js";

/**
 * Classifies errors into concise Russian diagnostics without exposing raw server
 * text or private paths. For writes, 5xx/404/408/proxy/network/invalid_response
 * never prove rejection. Both 403 and 409 on uploads indicate integrity conflicts.
 */
export function classifyFirstSendError(
  err: unknown,
  context: FirstSendErrorContext,
  supportsRecovery = true,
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
  const isUncertain =
    apiErr.isUncertain ||
    (isWrite &&
      (apiErr.status === 0 ||
        apiErr.status === 404 ||
        apiErr.status === 408 ||
        apiErr.status >= 500 ||
        apiErr.code === "internal_error" ||
        apiErr.code === "node_offline"));

  let message: string;
  if (isIntegrityConflict) {
    message =
      "Проверка файла на машине не пройдена. Копия могла остаться в сессии. Уберите вложение или загрузите файл заново.";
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
        ? "Ответ на загрузку не получен, а эта машина не проверяет статус файла. Копия могла остаться в сессии. Уберите вложение или загрузите файл заново."
        : supportsRecovery
          ? "Ответ не получен, результат неизвестен. Нажмите «Сверить» перед повтором."
          : "Ответ не получен, результат неизвестен. Проверьте сессии перед новым действием.";
  } else if (apiErr.isConflict) {
    message =
      context === "input"
        ? "Предыдущая отправка уже принята с другим содержимым. Введённый текст остался локально, нажмите «Сверить»."
        : "Операция конфликтует с уже принятым запросом. Нажмите «Сверить».";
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
    },
    isUncertain,
    isConflict: apiErr.isConflict,
    isNotFound: apiErr.isNotFound,
    isIntegrityConflict,
  };
}

export function hydrateFromRecoveryRecord(record: FirstSendRecoveryRecord): {
  readonly files: FirstSendFile[];
  readonly attempt: FirstSendAttempt;
  readonly notice: string;
} {
  const files: FirstSendFile[] = record.uploads.map((upload) => ({
    attachmentId: upload.attachmentId,
    file: null,
    ref: null,
    status:
      upload.state === "removed"
        ? "removed"
        : upload.state === "accepted"
          ? "accepted"
          : upload.state === "uncertain"
            ? "uncertain"
            : "missing_after_reload",
    issue: null,
  }));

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

  const attempt: FirstSendAttempt = {
    nodeId: record.nodeId,
    supportsRecovery: record.supportsRecovery,
    createCommandId: record.createCommandId,
    createRequest: null,
    fromStorage: true,
    sessionId: record.sessionId,
    createUncertain: record.sessionId === null,
    input,
    issue: null,
  };

  let notice: string;
  if (record.sessionId === null) {
    notice = record.supportsRecovery
      ? "Создание сессии не подтверждено, текст не сохранился после перезагрузки. Нажмите «Сверить»."
      : "Создание сессии не подтверждено. Эта машина не поддерживает сверку, проверьте существующие сессии.";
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
  const uploads = files.map((item) => {
    let state: FirstSendPersistedUploadState;
    if (item.status === "removed") {
      state = "removed";
    } else if (item.status === "accepted") {
      state = "accepted";
    } else if (
      item.status === "uploading" ||
      item.status === "uncertain" ||
      item.status === "legacy_uncertain" ||
      item.status === "integrity_conflict"
    ) {
      state = "uncertain";
    } else {
      state = "pending";
    }
    return { attachmentId: item.attachmentId, state };
  });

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
    uploads,
    inputCommandId,
    inputAccepted,
  };
}

export function findContinuationBlocker(
  attempt: FirstSendAttempt,
  files: readonly FirstSendFile[],
): string | null {
  if (attempt.sessionId === null && attempt.createRequest === null) {
    return attempt.supportsRecovery
      ? "Параметры запуска не сохранились после перезагрузки. Нажмите «Сверить» или начните заново."
      : "Параметры запуска не сохранились после перезагрузки. Проверьте существующие сессии или начните заново.";
  }
  if (
    attempt.input.kind === "accepted" &&
    attempt.input.deliveryState !== "not_sent"
  ) {
    return attempt.supportsRecovery
      ? "Сообщение уже принято машиной. Нажмите «Сверить» или откройте сессию."
      : "Сообщение уже принято машиной. Откройте сессию для проверки доставки.";
  }
  if (attempt.input.kind === "uncertain" && attempt.input.pending === null) {
    return attempt.supportsRecovery
      ? "Исход отправки неизвестен, а исходный текст не сохранился. Нажмите «Сверить» или введите текст заново."
      : "Исход отправки неизвестен, а исходный текст не сохранился. Откройте сессию и проверьте переписку.";
  }
  for (const item of files) {
    if (item.status === "removed") continue;
    if (item.status === "accepted") {
      if (item.ref === null) {
        return "Не загружены данные уже принятого файла. Нажмите «Сверить».";
      }
      continue;
    }
    if (item.status === "integrity_conflict") {
      return (
        item.issue?.message ??
        "Проверка файла не пройдена. Уберите вложение или загрузите файл заново."
      );
    }
    if (item.status === "legacy_uncertain") {
      return "Статус загрузки файла неизвестен, машина не поддерживает сверку. Уберите вложение или загрузите файл заново.";
    }
    if (item.status === "uncertain" && item.file === null) {
      return "Локальный файл незавершённой загрузки потерян после перезагрузки. Нажмите «Сверить», прикрепите тот же файл или уберите вложение.";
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
        "Сообщение принято машиной, но не передано исполнителю. Проверьте текст и отправьте новую попытку.",
    };
  }
  if (deliveryState === "uncertain") {
    return {
      code: "peer_outcome_uncertain",
      message:
        "Сообщение принято машиной, но доставка исполнителю не подтверждена. Проверьте сессию перед новым действием.",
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
