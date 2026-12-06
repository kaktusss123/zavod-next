import type {
  AttachmentRef,
  Capabilities,
  NodeInfo,
  Schemas,
} from "../gen/client.js";
import { ApiError, type ApiErrorCode } from "./api.js";
import type {
  FirstSendPersistedUploadState,
  FirstSendRecoveryRecord,
} from "./firstSendRecoveryStorage.js";

export interface TextSelection {
  readonly start: number;
  readonly end: number;
}

export interface FirstSendIssue {
  readonly code: ApiErrorCode | "validation" | "storage" | "policy";
  readonly message: string;
  readonly notFoundOnReconcile?: boolean;
}

export type FirstSendFileStatus =
  | "pending"
  | "needs_node_confirmation"
  | "uploading"
  | "accepted"
  | "failed"
  | "uncertain"
  | "legacy_uncertain"
  | "integrity_conflict"
  | "missing_after_reload"
  | "removed";

export interface FirstSendFile {
  readonly attachmentId: string;
  readonly file: File | null;
  readonly ref: AttachmentRef | null;
  readonly status: FirstSendFileStatus;
  readonly issue: FirstSendIssue | null;
}

export interface FirstSendDraft {
  readonly text: string;
  readonly selection: TextSelection | null;
  readonly nodeId: string | null;
  readonly projectPaths: readonly string[];
  readonly harness: string | null;
  readonly modelId: string | null;
  readonly thinkingLevel: string | null;
  readonly permissionMode: string | null;
  readonly title: string;
}

export interface FrozenPendingInput {
  readonly commandId: string;
  readonly request: Readonly<Schemas["SubmitInputRequest"]>;
}

export type FirstSendInputState =
  | { readonly kind: "idle" }
  | {
      readonly kind: "uncertain";
      readonly commandId: string;
      readonly pending: FrozenPendingInput | null;
    }
  | {
      readonly kind: "accepted";
      readonly commandId: string;
      readonly deliveryAttemptId: string | null;
      readonly deliveryState: Exclude<Schemas["DeliveryState"], "delivered"> | null;
    }
  | { readonly kind: "rejected" };

export interface FirstSendAttempt {
  readonly nodeId: string;
  readonly supportsRecovery: boolean;
  readonly createCommandId: string;
  readonly createRequest: Readonly<Schemas["CreateSessionRequest"]> | null;
  readonly fromStorage: boolean;
  readonly sessionId: string | null;
  readonly createUncertain: boolean;
  readonly input: FirstSendInputState;
  readonly issue: FirstSendIssue | null;
}

export interface CompletedSessionNotice {
  readonly nodeId: string;
  readonly sessionId: string;
  readonly deliveryState: Schemas["DeliveryState"] | null;
}

export type FirstSendActionResult =
  | {
      readonly kind: "completed";
      readonly target: { readonly nodeId: string; readonly sessionId: string };
      readonly shouldNavigate: boolean;
      readonly deliveryState: Schemas["DeliveryState"] | null;
    }
  | {
      readonly kind: "accepted_not_delivered";
      readonly target: { readonly nodeId: string; readonly sessionId: string };
      readonly deliveryState: Exclude<Schemas["DeliveryState"], "delivered"> | null;
      readonly deliveryAttemptId: string | null;
    }
  | {
      readonly kind: "needs_action";
      readonly reason: string;
      readonly sessionId: string | null;
      readonly storageBlocked?: boolean;
    }
  | { readonly kind: "busy" }
  | { readonly kind: "aborted" }
  | { readonly kind: "invalid"; readonly reason: string };

export type FirstSendErrorContext =
  | "create"
  | "upload"
  | "upload_reconcile"
  | "input"
  | "reconcile"
  | "known_projects";

export interface ClassifiedFirstSendError {
  readonly issue: FirstSendIssue;
  readonly isUncertain: boolean;
  readonly isConflict: boolean;
  readonly isNotFound: boolean;
  readonly isIntegrityConflict: boolean;
}

const ELEVATED_PERMISSION_RE =
  /^(?:never)$|full|danger|bypass|unrestricted|yolo|allow[-_]?all|auto[-_]?approve/i;

export function isElevatedPermissionMode(mode: string): boolean {
  return ELEVATED_PERMISSION_RE.test(mode.trim());
}

export function requiresExplicitRemoval(item: FirstSendFile): boolean {
  return (
    item.status === "integrity_conflict" ||
    item.status === "legacy_uncertain" ||
    item.status === "uncertain"
  );
}

export function createEmptyFirstSendDraft(): FirstSendDraft {
  return {
    text: "",
    selection: null,
    nodeId: null,
    projectPaths: [],
    harness: null,
    modelId: null,
    thinkingLevel: null,
    permissionMode: null,
    title: "",
  };
}

export function createPendingFile(
  attachmentId: string,
  file: File,
): FirstSendFile {
  return {
    attachmentId,
    file,
    ref: null,
    status: "pending",
    issue: null,
  };
}

export function deduplicatePaths(paths: readonly string[]): string[] {
  const seen = new Set<string>();
  const result: string[] = [];
  for (const raw of paths) {
    if (!raw || seen.has(raw)) continue;
    seen.add(raw);
    result.push(raw);
  }
  return result;
}

export function freezePendingInput(
  commandId: string,
  text: string,
  attachments: readonly AttachmentRef[],
): FrozenPendingInput {
  const frozenAttachments = Object.freeze(
    attachments.map((att) => Object.freeze({ ...att })),
  );
  const request: Schemas["SubmitInputRequest"] = Object.freeze({
    mode: "send",
    text,
    ...(frozenAttachments.length > 0
      ? { attachments: frozenAttachments as AttachmentRef[] }
      : {}),
  });
  return Object.freeze({ commandId, request });
}

/**
 * Reconciles launch parameters against advertised node capabilities using
 * metadata only (no harness-name branching) and never defaults to elevated access.
 */
export function reconcileDraftWithCapabilities(
  draft: FirstSendDraft,
  capabilities: readonly Capabilities[],
): FirstSendDraft {
  if (capabilities.length === 0) {
    return {
      ...draft,
      harness: null,
      modelId: null,
      thinkingLevel: null,
      permissionMode: null,
    };
  }

  const cap =
    capabilities.find((entry) => entry.harness === draft.harness) ??
    capabilities[0];

  const model =
    cap.models.find((entry) => entry.id === draft.modelId) ??
    cap.models[0] ??
    null;

  const thinkingLevels =
    cap.supportsThinking && model?.thinkingLevels ? model.thinkingLevels : [];
  const thinkingLevel =
    draft.thinkingLevel && thinkingLevels.includes(draft.thinkingLevel)
      ? draft.thinkingLevel
      : (thinkingLevels[0] ?? null);

  const permissionMode =
    draft.permissionMode && cap.permissionModes.includes(draft.permissionMode)
      ? draft.permissionMode
      : (cap.permissionModes.find((mode) => !isElevatedPermissionMode(mode)) ??
        null);

  return {
    ...draft,
    harness: cap.harness,
    modelId: model?.id ?? null,
    thinkingLevel,
    permissionMode,
  };
}

/**
 * Populates only unset (null) launch parameters from node capabilities.
 * Never silently replaces a user's existing selection if it disappears from
 * capabilities, and never auto-selects an elevated permission mode.
 */
export function populateMissingDraftCapabilities(
  draft: FirstSendDraft,
  capabilities: readonly Capabilities[],
): FirstSendDraft {
  if (capabilities.length === 0) return draft;

  const harness = draft.harness ?? capabilities[0].harness;
  const cap = capabilities.find((entry) => entry.harness === harness);
  if (!cap) return draft;

  let modelId = draft.modelId;
  if (modelId === null && cap.models.length > 0) {
    modelId = cap.models[0].id;
  }

  const selectedModel =
    modelId !== null
      ? (cap.models.find((entry) => entry.id === modelId) ?? null)
      : null;

  let thinkingLevel = draft.thinkingLevel;
  if (
    thinkingLevel === null &&
    cap.supportsThinking &&
    selectedModel?.thinkingLevels &&
    selectedModel.thinkingLevels.length > 0
  ) {
    thinkingLevel = selectedModel.thinkingLevels[0];
  }

  let permissionMode = draft.permissionMode;
  if (permissionMode === null) {
    permissionMode =
      cap.permissionModes.find((mode) => !isElevatedPermissionMode(mode)) ??
      null;
  }

  if (
    harness === draft.harness &&
    modelId === draft.modelId &&
    thinkingLevel === draft.thinkingLevel &&
    permissionMode === draft.permissionMode
  ) {
    return draft;
  }

  return {
    ...draft,
    harness,
    modelId,
    thinkingLevel,
    permissionMode,
  };
}

/**
 * Lists human-readable Russian conflict explanations when previously chosen
 * draft parameters are no longer present in the target node's capabilities.
 */
export function findDraftCapabilityConflicts(
  draft: FirstSendDraft,
  capabilities: readonly Capabilities[],
): string[] {
  const conflicts: string[] = [];
  if (!draft.harness) return conflicts;

  const cap = capabilities.find((entry) => entry.harness === draft.harness);
  if (!cap) {
    conflicts.push(
      `Выбранная среда запуска «${draft.harness}» больше недоступна на этой машине. Выберите доступную среду.`,
    );
    return conflicts;
  }

  if (draft.modelId !== null) {
    const model = cap.models.find((entry) => entry.id === draft.modelId);
    if (!model) {
      conflicts.push(
        `Выбранная модель «${draft.modelId}» больше недоступна на этой машине. Выберите доступную модель.`,
      );
    } else if (draft.thinkingLevel !== null) {
      const allowedLevels =
        cap.supportsThinking && model.thinkingLevels ? model.thinkingLevels : [];
      if (!allowedLevels.includes(draft.thinkingLevel)) {
        conflicts.push(
          `Выбранная глубина рассуждения «${draft.thinkingLevel}» больше не поддерживается моделью «${model.displayName}».`,
        );
      }
    }
  } else if (draft.thinkingLevel !== null) {
    conflicts.push(
      `Выбранная глубина рассуждения «${draft.thinkingLevel}» больше недоступна без выбранной модели.`,
    );
  }

  if (
    draft.permissionMode !== null &&
    !cap.permissionModes.includes(draft.permissionMode)
  ) {
    conflicts.push(
      `Выбранный режим доступа «${draft.permissionMode}» больше недоступен на этой машине. Выберите доступный режим.`,
    );
  }

  return conflicts;
}

/**
 * Validates draft launch parameters against the live target node right before
 * starting a new first-send attempt. Never invents unsupported parameters.
 */
export function validateLaunchDraft(
  draft: FirstSendDraft,
  node: NodeInfo | undefined,
  files: readonly FirstSendFile[],
):
  | { readonly ok: true; readonly request: Readonly<Schemas["CreateSessionRequest"]> }
  | { readonly ok: false; readonly reason: string } {
  if (!draft.nodeId) {
    return { ok: false, reason: "Выберите машину перед отправкой." };
  }
  if (!node) {
    return { ok: false, reason: "Выбранная машина недоступна." };
  }
  if (node.state !== "online") {
    return {
      ok: false,
      reason: "Выбранная машина не в сети. Текст остался в этой вкладке.",
    };
  }
  if (!draft.harness) {
    return { ok: false, reason: "Выберите среду запуска перед отправкой." };
  }
  const cap = node.capabilities.find((entry) => entry.harness === draft.harness);
  if (!cap) {
    return {
      ok: false,
      reason: "Выбранная среда запуска больше недоступна на этой машине.",
    };
  }

  let selectedModel: Capabilities["models"][number] | null = null;
  if (draft.modelId !== null) {
    selectedModel = cap.models.find((m) => m.id === draft.modelId) ?? null;
    if (!selectedModel) {
      return {
        ok: false,
        reason: "Выбранная модель больше недоступна на этой машине.",
      };
    }
  } else if (cap.models.length > 0) {
    return { ok: false, reason: "Выберите модель перед отправкой." };
  }

  if (draft.thinkingLevel !== null) {
    const allowedLevels =
      cap.supportsThinking && selectedModel?.thinkingLevels
        ? selectedModel.thinkingLevels
        : [];
    if (!allowedLevels.includes(draft.thinkingLevel)) {
      return {
        ok: false,
        reason: "Выбранный уровень рассуждения не поддерживается этой моделью.",
      };
    }
  }

  if (
    draft.permissionMode !== null &&
    !cap.permissionModes.includes(draft.permissionMode)
  ) {
    return {
      ok: false,
      reason: "Выбранный режим доступа больше недоступен на этой машине.",
    };
  }

  const activeFiles = files.filter((f) => f.status !== "removed");
  if (activeFiles.some((f) => f.status === "needs_node_confirmation")) {
    return {
      ok: false,
      reason:
        "После смены машины подтвердите адресата для выбранных файлов или выберите их заново.",
    };
  }
  if (!draft.text.trim() && activeFiles.length === 0) {
    return {
      ok: false,
      reason: "Введите сообщение или прикрепите файл перед отправкой.",
    };
  }

  const trimmedTitle = draft.title.trim();
  const projectPaths = deduplicatePaths(draft.projectPaths);
  const req: Schemas["CreateSessionRequest"] = {
    harness: cap.harness,
    ...(trimmedTitle ? { title: trimmedTitle } : {}),
    ...(selectedModel ? { modelId: selectedModel.id } : {}),
    ...(draft.thinkingLevel ? { thinkingLevel: draft.thinkingLevel } : {}),
    ...(draft.permissionMode ? { permissionMode: draft.permissionMode } : {}),
    ...(projectPaths.length > 0
      ? { projectPaths: Object.freeze(projectPaths) as string[] }
      : {}),
  };
  return { ok: true, request: Object.freeze(req) };
}

/**
 * Classifies errors into safe Russian user-facing diagnostics without ever
 * exposing raw server text or private filesystem paths.
 * For write operations, 5xx, 404, 408, proxy, network, and invalid_response
 * outcomes never prove rejection.
 */
export function classifyFirstSendError(
  err: unknown,
  context: FirstSendErrorContext,
): ClassifiedFirstSendError {
  const apiErr =
    err instanceof ApiError
      ? err
      : new ApiError(0, "network_error", "Connection lost");

  const isWrite =
    context === "create" || context === "upload" || context === "input";
  const isIntegrityConflict =
    (context === "upload" && apiErr.isConflict) ||
    (context === "upload_reconcile" && (apiErr.isForbidden || apiErr.isConflict));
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
      "Проверка целостности вложения не пройдена или обнаружен конфликт. Копия файла уже могла сохраниться на узле; не считайте его отсутствующим или готовым. Осознанно удалите это вложение, чтобы продолжить, и при необходимости выберите файл заново.";
  } else if (apiErr.isNodeOffline) {
    message = isWrite
      ? "Узел стал недоступен во время записи; отказ не доказан. Текст остался в этой вкладке; выполните сверку после возвращения узла."
      : "Целевой узел не в сети. Повторите проверку после возвращения узла.";
  } else if (apiErr.code === "invalid_response") {
    message =
      "Получен некорректный ответ сервера; исход операции неизвестен. Не очищайте форму и выполните сверку перед повтором.";
  } else if (apiErr.status === 408 || apiErr.status === 504) {
    message =
      "Истекло время ожидания ответа; отказ не доказан. Выполните сверку квитанций перед повтором.";
  } else if (isUncertain) {
    message =
      "Исход записи неизвестен из-за обрыва связи, ошибки прокси или сервера; отказ не доказан. Выполните сверку или повторите с тем же ключом.";
  } else if (apiErr.isConflict) {
    message =
      context === "input"
        ? "Конфликт ключа: ввод с этим ключом уже принят с другим содержимым. Выполните сверку, чтобы проверить принятую квитанцию."
        : "Конфликт с уже существующим ключом команды. Выполните сверку для проверки результата.";
  } else if (apiErr.code === "payload_too_large") {
    message =
      context === "upload"
        ? "Файл превышает допустимый размер загрузки на узле."
        : "Сообщение или вложения превышают допустимый размер запроса на узле.";
  } else if (apiErr.isNotFound) {
    message =
      context === "reconcile" || context === "upload_reconcile"
        ? "Запись на момент чтения не найдена. Это не доказывает отказ запроса, находящегося в пути."
        : "Запрошенный ресурс не найден на узле.";
  } else if (apiErr.isForbidden) {
    message = "Операция отклонена политикой узла или проверкой целостности.";
  } else if (apiErr.code === "unauthorized") {
    message = "Для обращения к узлу требуется авторизация.";
  } else if (apiErr.code === "bad_request") {
    message =
      context === "reconcile" ||
      context === "upload_reconcile" ||
      context === "known_projects"
        ? "Узел отклонил запрос восстановления или не поддерживает эту операцию."
        : context === "create"
          ? "Узел отклонил запуск из-за некорректных параметров или пути проекта. Проверьте выбранные пути и настройки."
          : "Узел отклонил запрос из-за некорректных параметров.";
  } else {
    message = "Операция отклонена целевым узлом.";
  }

  return {
    issue: {
      code: apiErr.code,
      message,
      ...(apiErr.isNotFound && (context === "reconcile" || context === "upload_reconcile")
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
          }
        : {
            kind: "uncertain",
            commandId: record.inputCommandId,
            pending: null,
          };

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
    notice =
      "Восстановлена незавершённая попытка: создание сессии не подтверждено. Выполните сверку квитанций; текст сообщения не сохранялся на диске.";
  } else if (record.inputCommandId !== null && record.inputAccepted) {
    notice =
      "Восстановлена незавершённая попытка: ввод был принят узлом, осталось сверить статус доставки.";
  } else if (record.inputCommandId !== null) {
    notice =
      "Восстановлена незавершённая попытка: исход отправки сообщения неизвестен, а текст потерян после перезагрузки. Выполните сверку или осознанно повторите ввод с тем же ключом.";
  } else if (files.some((f) => f.status !== "removed")) {
    notice =
      "Восстановлена незавершённая попытка: сессия создана, осталось сверить или заново выбрать вложения и ввести текст сообщения.";
  } else {
    notice =
      "Восстановлена незавершённая попытка: сессия создана, осталось ввести сообщение и продолжить отправку.";
  }

  if (!record.supportsRecovery) {
    notice +=
      " Целевой узел не поддерживает сверку квитанций; проверьте существующие сессии перед новым действием.";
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
    return "Параметры создания сессии потеряны после перезагрузки. Выполните сверку квитанций или откажитесь от попытки.";
  }
  if (
    attempt.input.kind === "accepted" &&
    attempt.input.deliveryState !== "not_sent"
  ) {
    return "Ввод уже принят узлом; автоматический повтор запрещён. Выполните сверку или откройте сессию.";
  }
  if (attempt.input.kind === "uncertain" && attempt.input.pending === null) {
    return "Исход ввода неизвестен, а исходный текст потерян после перезагрузки. Выполните сверку или осознанно повторите ввод с тем же ключом.";
  }
  for (const item of files) {
    if (item.status === "removed") continue;
    if (item.status === "accepted") {
      if (item.ref === null) {
        return "Для ранее принятого вложения не загружены метаданные после перезагрузки. Выполните сверку перед отправкой.";
      }
      continue;
    }
    if (item.status === "integrity_conflict") {
      return (
        item.issue?.message ??
        "Устраните конфликт целостности вложения перед продолжением."
      );
    }
    if (item.status === "legacy_uncertain") {
      return "Исход загрузки на узле без сверки неизвестен. Осознанно удалите вложение или откройте сессию, чтобы избежать дубликата.";
    }
    if (item.status === "uncertain" && item.file === null) {
      return "Локальный файл незавершённой загрузки потерян после перезагрузки. Выполните сверку, прикрепите тот же файл заново или осознанно удалите вложение.";
    }
    if (item.status === "missing_after_reload") {
      return "Выберите потерянный после перезагрузки файл заново или удалите его перед продолжением.";
    }
    if (item.file === null) {
      return "Отсутствует локальный файл для загрузки.";
    }
  }
  return null;
}
