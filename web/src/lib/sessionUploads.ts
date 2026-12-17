import type { AttachmentRef } from "../gen/client.js";
import { ApiError, type ZavodApi } from "./api.js";
import { isNonEmptyString } from "./firstSendApi.js";
import {
  classifyFirstSendError,
  resolveUploadFailureStatus,
} from "./firstSendTransitions.js";

export type SessionUploadStatus =
  | "uploading"
  | "accepted"
  | "failed"
  | "uncertain"
  | "integrity_conflict";

export interface SessionUploadItem {
  readonly localId: string;
  readonly file: File | null;
  readonly name: string;
  readonly sizeBytes: number;
  readonly mimeType: string;
  readonly status: SessionUploadStatus;
  readonly ref: AttachmentRef | null;
  readonly error: string | null;
  readonly reconciling: boolean;
}

export function createUploadingItem(
  localId: string,
  file: File,
): SessionUploadItem {
  return {
    localId,
    file,
    name: file.name || "Вложение",
    sizeBytes: file.size,
    mimeType: file.type || "application/octet-stream",
    status: "uploading",
    ref: null,
    error: null,
    reconciling: false,
  };
}

export function hasIncompleteSessionUploads(
  uploads: readonly SessionUploadItem[],
): boolean {
  return uploads.some((u) => u.status !== "accepted" || u.ref === null);
}

export function getIncompleteUploadsBlocker(
  uploads: readonly SessionUploadItem[],
): string | null {
  if (uploads.some((u) => u.status === "uploading" || u.reconciling)) {
    return "Дождитесь завершения загрузки вложений";
  }
  const unconfirmed = uploads.filter(
    (u) => u.status === "uncertain" || u.status === "integrity_conflict",
  );
  if (unconfirmed.length > 0) {
    return unconfirmed.some((u) => u.status === "uncertain")
      ? "Сверьте или уберите неподтверждённые вложения"
      : "Уберите или загрузите заново неподтверждённые вложения";
  }
  if (uploads.some((u) => u.status === "failed")) {
    return "Повторите или уберите вложения с ошибкой";
  }
  if (hasIncompleteSessionUploads(uploads)) {
    return "Дождитесь завершения загрузки вложений";
  }
  return null;
}

export function isSessionUploadProblem(status: SessionUploadStatus): boolean {
  return (
    status === "failed" ||
    status === "uncertain" ||
    status === "integrity_conflict"
  );
}

export function sessionUploadStatusLabel(item: SessionUploadItem): string {
  if (item.reconciling) return "Сверка…";
  switch (item.status) {
    case "uploading":
      return "Загрузка…";
    case "accepted":
      return "Загружен";
    case "failed":
      return "Ошибка загрузки";
    case "uncertain":
      return "Статус загрузки неизвестен";
    case "integrity_conflict":
      return "Ошибка проверки файла";
  }
}

const UNCERTAIN_COPY_WARNING = "Копия файла могла остаться в сессии.";

export function resolveSessionUploadError(item: SessionUploadItem): string | null {
  if (item.status === "uncertain") {
    return item.error
      ? `${item.error} ${UNCERTAIN_COPY_WARNING}`
      : `Статус загрузки неизвестен. ${UNCERTAIN_COPY_WARNING}`;
  }
  return item.error;
}

export function getAcceptedAttachments(
  uploads: readonly SessionUploadItem[],
): AttachmentRef[] {
  const seen = new Set<string>();
  const refs: AttachmentRef[] = [];
  for (const item of uploads) {
    if (item.status === "accepted" && item.ref && !seen.has(item.ref.id)) {
      seen.add(item.ref.id);
      refs.push(item.ref);
    }
  }
  return refs;
}

export type SessionUploadOutcome =
  | { readonly ok: true; readonly ref: AttachmentRef }
  | {
      readonly ok: false;
      readonly status: Exclude<SessionUploadStatus, "uploading" | "accepted">;
      readonly error: string;
    };

export const UPLOAD_CANCELED_MESSAGE =
  "Загрузка отменена. Проверьте статус перед повтором или уберите вложение.";

/**
 * Executes a single session attachment upload via idempotent PUT (CommandIntake).
 * Never retries automatically on lost responses or cancellation.
 */
export async function executeSessionFileUpload(
  api: ZavodApi,
  nodeId: string,
  sessionId: string,
  attachmentId: string,
  file: File,
  prevStatus: SessionUploadStatus,
  signal?: AbortSignal,
): Promise<SessionUploadOutcome> {
  try {
    const ref = signal
      ? await api.putSessionUpload(nodeId, sessionId, attachmentId, file, { signal })
      : await api.putSessionUpload(nodeId, sessionId, attachmentId, file);
    if (!isNonEmptyString(ref?.id) || ref.id !== attachmentId) {
      throw new ApiError(200, "invalid_response", "Mismatched attachmentId");
    }
    return { ok: true, ref };
  } catch (err) {
    if (signal?.aborted) {
      return {
        ok: false,
        status: "uncertain",
        error: UPLOAD_CANCELED_MESSAGE,
      };
    }
    const classified = classifyFirstSendError(err, "upload");
    const resolved = resolveUploadFailureStatus(prevStatus, classified);
    const status: Exclude<SessionUploadStatus, "uploading" | "accepted"> =
      resolved === "integrity_conflict" || resolved === "uncertain"
        ? resolved
        : "failed";
    const detail =
      err instanceof ApiError &&
      err.code === "payload_too_large" &&
      err.message.trim()
        ? ` ${err.message.trim()}`
        : "";
    return {
      ok: false,
      status,
      error: `${classified.issue.message}${detail}`,
    };
  }
}

export type SessionUploadReconcileOutcome =
  | { readonly kind: "accepted"; readonly ref: AttachmentRef }
  | { readonly kind: "integrity_conflict"; readonly error: string }
  | { readonly kind: "uncertain"; readonly error: string };

/**
 * Queries GET /uploads/{attachmentId} to verify whether an uncertain upload
 * was accepted without re-sending bytes.
 */
export async function executeSessionUploadReconcile(
  api: ZavodApi,
  nodeId: string,
  sessionId: string,
  attachmentId: string,
): Promise<SessionUploadReconcileOutcome> {
  try {
    const ref = await api.getSessionUpload(nodeId, sessionId, attachmentId);
    if (!isNonEmptyString(ref?.id) || ref.id !== attachmentId) {
      throw new ApiError(200, "invalid_response", "Mismatched attachmentId");
    }
    return { kind: "accepted", ref };
  } catch (err) {
    const classified = classifyFirstSendError(err, "upload_reconcile");
    if (classified.isIntegrityConflict) {
      return {
        kind: "integrity_conflict",
        error: classified.issue.message,
      };
    }
    return {
      kind: "uncertain",
      error: classified.issue.message,
    };
  }
}
