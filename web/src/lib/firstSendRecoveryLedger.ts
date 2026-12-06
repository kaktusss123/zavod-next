import {
  clearFirstSendRecoveryRecord,
  readFirstSendRecoveryRecord,
  resolveStorage,
  writeFirstSendRecoveryRecord,
  type FirstSendRecoveryRecord,
  type KeyValueStorage,
} from "./firstSendRecoveryStorage.js";
import type { FirstSendDraft, FirstSendFile } from "./firstSendState.js";

export const STORAGE_UNAVAILABLE_WARNING =
  "Не удалось сохранить состояние запуска в памяти вкладки. После перезагрузки восстановление будет недоступно.";
export const STORAGE_READ_FAILED_WARNING =
  "Не удалось прочитать сохранённое состояние запуска в памяти вкладки. Там может оставаться незавершённая попытка. Повторите проверку перед запуском или продолжите без восстановления.";
export const PERSISTED_WRITE_FAILED_WARNING =
  "Не удалось обновить запись восстановления в памяти вкладки. Прежняя запись сохранена, поэтому новые загрузки и отправка с новым ключом заблокированы. Освободите место и повторите проверку или сверьте текущую попытку.";
export const STORAGE_DELETE_FAILED_WARNING =
  "Не удалось очистить завершённую запись восстановления в памяти вкладки. После перезагрузки может вернуться прежняя попытка. Повторите очистку.";
export const STALE_CONFLICT_STORAGE_WARNING =
  "Не удалось обновить или очистить запись восстановления после конфликта. После перезагрузки могут остаться устаревшие данные — не привязывайте попытку к чужой сессии и повторите очистку.";
export const CORRUPTED_STORAGE_NOTICE =
  "Повреждённая запись восстановления очищена. Проверьте существующие сессии перед новым запуском.";

export type RecoveryStorageState =
  | {
      readonly kind: "ok";
      readonly persistedRecord: FirstSendRecoveryRecord | null;
    }
  | {
      readonly kind: "unavailable" | "read_failed" | "write_failed";
      readonly acknowledged: boolean;
    }
  | {
      readonly kind: "persisted_write_failed";
      readonly persistedRecord: FirstSendRecoveryRecord;
    }
  | {
      readonly kind: "stale_cleanup";
      readonly staleCreateCommandId: string | null;
      readonly reason: "delete" | "conflict";
    }
  | {
      readonly kind: "draft_conflict";
      readonly record: FirstSendRecoveryRecord;
      readonly message: string;
    };

export type LedgerInspectOutcome =
  | { readonly kind: "ok" }
  | { readonly kind: "hydrate"; readonly record: FirstSendRecoveryRecord }
  | { readonly kind: "corrupted"; readonly notice: string }
  | {
      readonly kind: "blocked";
      readonly reason: string;
      readonly allowContinueWithoutStorage: boolean;
    };

export type PersistStep =
  | { readonly kind: "create" }
  | { readonly kind: "upload"; readonly attachmentId: string }
  | { readonly kind: "input" };

export interface PersistOptions {
  readonly step?: PersistStep;
  readonly clearUnsafeConflictOnFailure?: boolean;
}

export interface InspectResult {
  readonly state: RecoveryStorageState;
  readonly outcome: LedgerInspectOutcome;
}

export interface PersistResult {
  readonly state: RecoveryStorageState;
  readonly ok: boolean;
}

export interface ClearResult {
  readonly state: RecoveryStorageState;
  readonly cleared: boolean;
}

export function createInitialStorageState(): RecoveryStorageState {
  return { kind: "ok", persistedRecord: null };
}

export function isRecoveryStorageAcknowledged(state: RecoveryStorageState): boolean {
  return (
    (state.kind === "unavailable" ||
      state.kind === "read_failed" ||
      state.kind === "write_failed") &&
    state.acknowledged
  );
}

export function canAcknowledgeRecoveryStorage(state: RecoveryStorageState): boolean {
  return (
    (state.kind === "unavailable" ||
      state.kind === "read_failed" ||
      state.kind === "write_failed") &&
    !state.acknowledged
  );
}

export function acknowledgeRecoveryStorage(state: RecoveryStorageState): RecoveryStorageState {
  if (
    (state.kind === "unavailable" ||
      state.kind === "read_failed" ||
      state.kind === "write_failed") &&
    !state.acknowledged
  ) {
    return { kind: state.kind, acknowledged: true };
  }
  return state;
}

export function getRecoveryStorageMessage(state: RecoveryStorageState): string | null {
  switch (state.kind) {
    case "ok":
      return null;
    case "unavailable":
    case "write_failed":
      return STORAGE_UNAVAILABLE_WARNING;
    case "read_failed":
      return STORAGE_READ_FAILED_WARNING;
    case "persisted_write_failed":
      return PERSISTED_WRITE_FAILED_WARNING;
    case "stale_cleanup":
      return state.reason === "conflict"
        ? STALE_CONFLICT_STORAGE_WARNING
        : STORAGE_DELETE_FAILED_WARNING;
    case "draft_conflict":
      return state.message;
  }
}

export function getRecoveryStorageRetryLabel(
  state: RecoveryStorageState,
): "Повторить проверку" | "Повторить очистку" {
  return state.kind === "stale_cleanup" ? "Повторить очистку" : "Повторить проверку";
}

export function hasIncompatibleLocalMaterials(
  draft: FirstSendDraft,
  files: readonly FirstSendFile[],
): boolean {
  return (
    draft.text.trim().length > 0 ||
    draft.title.trim().length > 0 ||
    draft.projectPaths.length > 0 ||
    files.some((f) => f.status !== "removed")
  );
}

export function buildDraftConflictMessage(
  draft: FirstSendDraft,
  files: readonly FirstSendFile[],
  record: FirstSendRecoveryRecord,
): string {
  const hasFiles = files.some((f) => f.status !== "removed");
  const nodeMismatch =
    draft.nodeId !== null && draft.nodeId !== record.nodeId
      ? ` Прежняя попытка относится к другой машине (${record.nodeId}).`
      : "";
  const filesNote = hasFiles
    ? " Локальный текст и прикреплённые файлы сохранены; при переходе к прежней попытке новые файлы будут убраны из формы."
    : " Локальный текст сохранён и не будет отправлен автоматически.";
  return `В памяти вкладки найдена прежняя незавершённая попытка.${nodeMismatch}${filesNote} Восстановите прежнюю попытку, сбросьте её или уберите локальные материалы и повторите проверку.`;
}

function buildActiveAttemptConflictMessage(
  activeNodeId: string,
  record: FirstSendRecoveryRecord,
): string {
  const nodeNote =
    activeNodeId !== record.nodeId
      ? ` Прежняя попытка относится к другой машине (${record.nodeId}).`
      : "";
  return `В памяти вкладки найдена другая незавершённая попытка.${nodeNote} Текущая попытка не записана, чтобы не затереть прежнюю. Завершите или сбросьте текущую попытку и повторите проверку.`;
}

function isStepPersisted(
  persisted: FirstSendRecoveryRecord,
  next: FirstSendRecoveryRecord,
  step: PersistStep,
): boolean {
  if (persisted.createCommandId !== next.createCommandId) return false;
  if (step.kind === "create") return true;
  if (step.kind === "input") {
    return next.inputCommandId !== null && persisted.inputCommandId === next.inputCommandId;
  }
  const nextUpload = next.uploads.find((u) => u.attachmentId === step.attachmentId);
  const savedUpload = persisted.uploads.find((u) => u.attachmentId === step.attachmentId);
  return Boolean(nextUpload && savedUpload && savedUpload.state === nextUpload.state);
}

function getPersistedRecord(state: RecoveryStorageState): FirstSendRecoveryRecord | null {
  if (state.kind === "ok" || state.kind === "persisted_write_failed") {
    return state.persistedRecord;
  }
  return null;
}

type SafeClearOutcome =
  | { readonly kind: "cleared" }
  | { readonly kind: "failed" }
  | { readonly kind: "other_record"; readonly record: FirstSendRecoveryRecord };

function clearExpectedRecord(
  storage: KeyValueStorage,
  expectedCreateCommandId: string | null,
): SafeClearOutcome {
  const current = readFirstSendRecoveryRecord(storage);
  if (current.kind === "empty") return { kind: "cleared" };
  if (current.kind === "unreadable") return { kind: "failed" };
  if (current.kind === "corrupted") {
    return current.cleared ? { kind: "cleared" } : { kind: "failed" };
  }
  if (current.record.createCommandId !== expectedCreateCommandId) {
    return { kind: "other_record", record: current.record };
  }
  return clearFirstSendRecoveryRecord(storage) ? { kind: "cleared" } : { kind: "failed" };
}

function blockedInspect(state: RecoveryStorageState): InspectResult {
  return {
    state,
    outcome: {
      kind: "blocked",
      reason: getRecoveryStorageMessage(state) ?? STORAGE_UNAVAILABLE_WARNING,
      allowContinueWithoutStorage: isRecoveryStorageAcknowledged(state),
    },
  };
}

/**
 * Inspects storage when no active attempt is in memory: hydrates an existing
 * record, stops on draft conflict, retries matching stale cleanup, or reports errors.
 */
export function inspectRecoveryStorage(
  customStorage: KeyValueStorage | null | undefined,
  prev: RecoveryStorageState,
  hasLocalMaterials: boolean,
  formatConflictMessage: (record: FirstSendRecoveryRecord) => string,
): InspectResult {
  const access = resolveStorage(customStorage);
  if (access.kind !== "ok") {
    if (prev.kind === "stale_cleanup") return blockedInspect(prev);
    const kind = access.kind === "unavailable" ? "unavailable" : "read_failed";
    return blockedInspect({ kind, acknowledged: prev.kind === kind ? prev.acknowledged : false });
  }

  const read = readFirstSendRecoveryRecord(access.storage);
  if (read.kind === "unreadable") {
    if (prev.kind === "stale_cleanup") return blockedInspect(prev);
    return blockedInspect({
      kind: "read_failed",
      acknowledged: prev.kind === "read_failed" ? prev.acknowledged : false,
    });
  }

  if (read.kind === "empty") {
    return { state: { kind: "ok", persistedRecord: null }, outcome: { kind: "ok" } };
  }

  if (read.kind === "corrupted") {
    if (read.cleared) {
      return {
        state: { kind: "ok", persistedRecord: null },
        outcome: { kind: "corrupted", notice: CORRUPTED_STORAGE_NOTICE },
      };
    }
    return blockedInspect({ kind: "stale_cleanup", staleCreateCommandId: null, reason: "delete" });
  }

  // Matching stale record from a completed/abandoned attempt: retry cleanup, never resurrect.
  // A different record is never deleted and proceeds to conflict/hydration below.
  if (
    prev.kind === "stale_cleanup" &&
    prev.staleCreateCommandId !== null &&
    read.record.createCommandId === prev.staleCreateCommandId
  ) {
    if (clearFirstSendRecoveryRecord(access.storage)) {
      return { state: { kind: "ok", persistedRecord: null }, outcome: { kind: "ok" } };
    }
    return blockedInspect(prev);
  }

  if (hasLocalMaterials) {
    return blockedInspect({
      kind: "draft_conflict",
      record: read.record,
      message: formatConflictMessage(read.record),
    });
  }

  return {
    state: { kind: "ok", persistedRecord: read.record },
    outcome: { kind: "hydrate", record: read.record },
  };
}

/**
 * Persists the latest attempt snapshot. Never overwrites unread or foreign records,
 * and blocks new unpersisted keys once a record for this attempt is already stored.
 */
export function persistRecoveryRecord(
  customStorage: KeyValueStorage | null | undefined,
  prev: RecoveryStorageState,
  nextRecord: FirstSendRecoveryRecord,
  options: PersistOptions = {},
): PersistResult {
  if (prev.kind === "read_failed") {
    return { state: prev, ok: prev.acknowledged };
  }
  if (prev.kind === "draft_conflict") {
    return { state: prev, ok: false };
  }

  const access = resolveStorage(customStorage);
  if (access.kind === "ok" && writeFirstSendRecoveryRecord(access.storage, nextRecord)) {
    return { state: { kind: "ok", persistedRecord: nextRecord }, ok: true };
  }

  // Conflict safety: never leave a pre-conflict create record that could bind a foreign session on reload.
  if (
    options.clearUnsafeConflictOnFailure &&
    nextRecord.sessionId === null &&
    nextRecord.createConflict !== undefined
  ) {
    if (access.kind === "ok") {
      const cleared = clearExpectedRecord(access.storage, nextRecord.createCommandId);
      if (cleared.kind === "cleared") {
        return { state: { kind: "write_failed", acknowledged: false }, ok: false };
      }
      if (cleared.kind === "other_record") {
        return {
          state: {
            kind: "draft_conflict",
            record: cleared.record,
            message: buildActiveAttemptConflictMessage(nextRecord.nodeId, cleared.record),
          },
          ok: false,
        };
      }
    }
    return {
      state: {
        kind: "stale_cleanup",
        staleCreateCommandId: nextRecord.createCommandId,
        reason: "conflict",
      },
      ok: false,
    };
  }

  const persisted = getPersistedRecord(prev);
  if (persisted !== null) {
    return {
      state: { kind: "persisted_write_failed", persistedRecord: persisted },
      ok: options.step ? isStepPersisted(persisted, nextRecord, options.step) : false,
    };
  }

  if (prev.kind === "stale_cleanup") {
    return { state: prev, ok: false };
  }

  const kind =
    access.kind === "unavailable"
      ? "unavailable"
      : access.kind === "error"
        ? "read_failed"
        : "write_failed";
  const acknowledged = isRecoveryStorageAcknowledged(prev);
  return { state: { kind, acknowledged }, ok: acknowledged };
}

/**
 * Retries persisting an active in-memory attempt, safely checking previously
 * unreadable storage without erasing another attempt's record.
 */
export function retryActiveRecoveryAttempt(
  customStorage: KeyValueStorage | null | undefined,
  prev: RecoveryStorageState,
  record: FirstSendRecoveryRecord,
): PersistResult {
  let baseState = prev;
  if (prev.kind === "read_failed" || prev.kind === "draft_conflict") {
    const access = resolveStorage(customStorage);
    if (access.kind !== "ok") return { state: prev, ok: false };
    const read = readFirstSendRecoveryRecord(access.storage);
    if (read.kind === "unreadable") return { state: prev, ok: false };
    if (read.kind === "corrupted") {
      if (!read.cleared) {
        return {
          state: { kind: "stale_cleanup", staleCreateCommandId: null, reason: "delete" },
          ok: false,
        };
      }
      baseState = { kind: "ok", persistedRecord: null };
    } else if (read.kind === "ok" && read.record.createCommandId !== record.createCommandId) {
      return {
        state: {
          kind: "draft_conflict",
          record: read.record,
          message: buildActiveAttemptConflictMessage(record.nodeId, read.record),
        },
        ok: false,
      };
    } else {
      baseState = { kind: "ok", persistedRecord: read.kind === "ok" ? read.record : null };
    }
  }
  return persistRecoveryRecord(customStorage, baseState, record, {
    clearUnsafeConflictOnFailure: record.sessionId === null && record.createConflict !== undefined,
  });
}

/**
 * Clears only the expected completed/abandoned/discarded record. Protects unread
 * and foreign records, entering `stale_cleanup` if both remove and overwrite fail.
 */
export function clearRecoveryRecord(
  customStorage: KeyValueStorage | null | undefined,
  prev: RecoveryStorageState,
  expectedCreateCommandId: string | null,
  formatConflictMessage: (record: FirstSendRecoveryRecord) => string,
): ClearResult {
  if (prev.kind === "read_failed") {
    return { state: prev, cleared: false };
  }
  if (
    prev.kind === "unavailable" ||
    prev.kind === "write_failed" ||
    (prev.kind === "ok" && prev.persistedRecord === null)
  ) {
    return { state: prev, cleared: true };
  }

  const access = resolveStorage(customStorage);
  if (access.kind === "ok") {
    const outcome = clearExpectedRecord(access.storage, expectedCreateCommandId);
    if (outcome.kind === "cleared") {
      return { state: { kind: "ok", persistedRecord: null }, cleared: true };
    }
    if (outcome.kind === "other_record") {
      return {
        state: {
          kind: "draft_conflict",
          record: outcome.record,
          message: formatConflictMessage(outcome.record),
        },
        cleared: false,
      };
    }
  }

  return {
    state: {
      kind: "stale_cleanup",
      staleCreateCommandId: expectedCreateCommandId,
      reason: "delete",
    },
    cleared: false,
  };
}
