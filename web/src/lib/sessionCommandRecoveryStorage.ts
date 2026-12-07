import {
  isSafeEntityId,
  resolveStorage,
  type KeyValueStorage,
  type StorageAccessResult,
} from "./firstSendRecoveryStorage.js";
import {
  isValidQueuePromoteVersion,
  validateQueuePromoteFields,
} from "./queuePromoteStorage.js";

export const SESSION_COMMAND_RECOVERY_STORAGE_KEY =
  "zavod.sessionCommandRecovery.v1";

export type KeyedSessionCommandKind =
  | "send"
  | "queue"
  | "steer"
  | "queue_promote"
  | "dialog_respond";

export type UnkeyedSessionCommandKind =
  | "session_stop"
  | "session_restart"
  | "queue_resume";

export type QueueMutationCommandKind = "queue_edit" | "queue_delete";

export type SessionCommandKind =
  | KeyedSessionCommandKind
  | UnkeyedSessionCommandKind
  | QueueMutationCommandKind;

export type SessionCommandRecoveryStatus =
  | "pending"
  | "uncertain"
  | "awaiting_sync"
  | "owner_uncertain";

export type UnkeyedCommandRecoveryStatus = "pending" | "uncertain";

interface BaseSessionCommandRecoveryRecord {
  readonly version: 1;
  readonly nodeId: string;
  readonly sessionId: string;
  readonly commandId: string;
  readonly status: SessionCommandRecoveryStatus;
  readonly deliveryAttemptId?: string;
}

export interface InputCommandRecoveryRecord
  extends BaseSessionCommandRecoveryRecord {
  readonly kind: "send" | "queue" | "steer";
  readonly expectedTurnId?: string;
  readonly dialogRequestId?: string;
}

export interface QueuePromoteCommandRecoveryRecord
  extends BaseSessionCommandRecoveryRecord {
  readonly kind: "queue_promote";
  readonly expectedTurnId: string;
  readonly msgId: string;
  readonly msgVersion: number;
}

export interface DialogRespondCommandRecoveryRecord
  extends BaseSessionCommandRecoveryRecord {
  readonly kind: "dialog_respond";
  readonly requestId: string;
}

export interface UnkeyedCommandRecoveryRecord {
  readonly version: 1;
  readonly kind: UnkeyedSessionCommandKind;
  readonly nodeId: string;
  readonly sessionId: string;
  readonly status: UnkeyedCommandRecoveryStatus;
  readonly nodeEpoch?: string;
  readonly seq?: number;
}

export interface QueueMutationTarget {
  readonly kind: QueueMutationCommandKind;
  readonly nodeId: string;
  readonly sessionId: string;
  readonly msgId: string;
  readonly msgVersion: number;
}

export interface QueueMutationCommandRecoveryRecord extends QueueMutationTarget {
  readonly version: 1;
  readonly status: UnkeyedCommandRecoveryStatus;
}

/**
 * Minimal recovery record stored in tab sessionStorage for addressed session
 * commands. Keyed commands store opaque idempotency identifiers; unkeyed
 * session-control commands (`session_stop`, `session_restart`, `queue_resume`)
 * and versioned queue mutations (`queue_edit`, `queue_delete`) store ONLY the
 * target address/version, kind, and temporary ambiguity status without
 * inventing a command key. Never persists user text, answers, file names/paths,
 * attachment contents, session settings, error bodies, or other private data.
 */
export type SessionCommandRecoveryRecord =
  | InputCommandRecoveryRecord
  | QueuePromoteCommandRecoveryRecord
  | DialogRespondCommandRecoveryRecord
  | UnkeyedCommandRecoveryRecord
  | QueueMutationCommandRecoveryRecord;

export type SessionCommandRecoveryRecordByKind<K extends SessionCommandKind> =
  K extends "send" | "queue" | "steer"
    ? InputCommandRecoveryRecord & { readonly kind: K }
    : K extends "queue_promote"
      ? QueuePromoteCommandRecoveryRecord
      : K extends "dialog_respond"
        ? DialogRespondCommandRecoveryRecord
        : K extends UnkeyedSessionCommandKind
          ? UnkeyedCommandRecoveryRecord & { readonly kind: K }
          : K extends QueueMutationCommandKind
            ? QueueMutationCommandRecoveryRecord & { readonly kind: K }
            : never;

export function makeUnkeyedRecoveryKey(
  kind: UnkeyedSessionCommandKind,
  nodeId: string,
  sessionId: string,
): string {
  return `unkeyed\u0000${kind}\u0000${nodeId}\u0000${sessionId}`;
}

export function makeQueueMutationRecoveryKey(
  target: QueueMutationTarget,
): string {
  return `queue_mut\u0000${target.kind}\u0000${target.nodeId}\u0000${target.sessionId}\u0000${target.msgId}\u0000${target.msgVersion}`;
}

export function getSessionCommandRecoveryRecordKey(
  record: SessionCommandRecoveryRecord,
): string {
  if ("commandId" in record) {
    return record.commandId;
  }
  if (record.kind === "queue_edit" || record.kind === "queue_delete") {
    return makeQueueMutationRecoveryKey(record);
  }
  return makeUnkeyedRecoveryKey(record.kind, record.nodeId, record.sessionId);
}

export type ReadSessionCommandRecoveryResult =
  | { readonly kind: "empty" }
  | { readonly kind: "corrupted"; readonly cleared: boolean }
  | { readonly kind: "unreadable" }
  | {
      readonly kind: "ok";
      readonly records: readonly SessionCommandRecoveryRecord[];
    };

const MAX_RECORDS = 128;

const VALID_STATUSES: ReadonlySet<string> =
  new Set<SessionCommandRecoveryStatus>([
    "pending",
    "uncertain",
    "awaiting_sync",
    "owner_uncertain",
  ]);

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function isRecoveryStatus(value: unknown): value is SessionCommandRecoveryStatus {
  return typeof value === "string" && VALID_STATUSES.has(value);
}

export function sanitizeSessionCommandRecoveryRecord(
  value: unknown,
): SessionCommandRecoveryRecord | null {
  if (!isRecord(value) || value.version !== 1) return null;
  const { nodeId, sessionId, kind, status } = value;

  if (!isSafeEntityId(nodeId) || !isSafeEntityId(sessionId)) {
    return null;
  }

  if (
    kind === "session_stop" ||
    kind === "session_restart" ||
    kind === "queue_resume"
  ) {
    if (status !== "pending" && status !== "uncertain") {
      return null;
    }
    if (kind === "queue_resume") {
      const { nodeEpoch, seq } = value;
      if (nodeEpoch !== undefined || seq !== undefined) {
        if (
          !isSafeEntityId(nodeEpoch) ||
          typeof seq !== "number" ||
          !Number.isSafeInteger(seq) ||
          seq < 1
        ) {
          return null;
        }
        return {
          version: 1,
          kind,
          nodeId,
          sessionId,
          status,
          nodeEpoch,
          seq,
        };
      }
    }
    return {
      version: 1,
      kind,
      nodeId,
      sessionId,
      status,
    };
  }

  if (kind === "queue_edit" || kind === "queue_delete") {
    const { msgId, msgVersion } = value;
    if (
      (status !== "pending" && status !== "uncertain") ||
      !isSafeEntityId(msgId) ||
      !isValidQueuePromoteVersion(msgVersion) ||
      !Number.isSafeInteger(msgVersion)
    ) {
      return null;
    }
    return {
      version: 1,
      kind,
      nodeId,
      sessionId,
      msgId,
      msgVersion,
      status,
    };
  }

  const { commandId, deliveryAttemptId } = value;
  if (!isSafeEntityId(commandId) || !isRecoveryStatus(status)) {
    return null;
  }
  if (deliveryAttemptId !== undefined && !isSafeEntityId(deliveryAttemptId)) {
    return null;
  }

  const base: BaseSessionCommandRecoveryRecord = {
    version: 1,
    nodeId,
    sessionId,
    commandId,
    status,
    ...(deliveryAttemptId !== undefined ? { deliveryAttemptId } : {}),
  };

  if (kind === "send" || kind === "queue" || kind === "steer") {
    const { expectedTurnId, dialogRequestId } = value;
    if (kind === "steer") {
      if (!isSafeEntityId(expectedTurnId)) return null;
    } else if (expectedTurnId !== undefined) {
      return null;
    }
    if (dialogRequestId !== undefined && !isSafeEntityId(dialogRequestId)) {
      return null;
    }
    return {
      ...base,
      kind,
      ...(kind === "steer" && typeof expectedTurnId === "string"
        ? { expectedTurnId }
        : {}),
      ...(dialogRequestId !== undefined ? { dialogRequestId } : {}),
    };
  }

  if (kind === "queue_promote") {
    const promoteFields = validateQueuePromoteFields(value);
    if (!promoteFields || !isValidQueuePromoteVersion(promoteFields.msgVersion)) {
      return null;
    }
    return {
      ...base,
      kind: "queue_promote",
      expectedTurnId: promoteFields.expectedTurnId,
      msgId: promoteFields.msgId,
      msgVersion: promoteFields.msgVersion,
    };
  }

  if (kind === "dialog_respond") {
    const { requestId } = value;
    if (!isSafeEntityId(requestId)) return null;
    return {
      ...base,
      kind: "dialog_respond",
      requestId,
    };
  }

  return null;
}

function selectRecordsWithinLimit(
  records: readonly SessionCommandRecoveryRecord[],
): {
  readonly records: SessionCommandRecoveryRecord[];
  readonly truncated: boolean;
} {
  if (records.length <= MAX_RECORDS) {
    return { records: [...records], truncated: false };
  }
  const existingKinds: SessionCommandRecoveryRecord[] = [];
  const queueMutations: SessionCommandRecoveryRecord[] = [];
  for (const record of records) {
    if (record.kind === "queue_edit" || record.kind === "queue_delete") {
      queueMutations.push(record);
    } else {
      existingKinds.push(record);
    }
  }
  return {
    records: [...existingKinds, ...queueMutations].slice(0, MAX_RECORDS),
    truncated: true,
  };
}

export function parseSessionCommandRecoveryRecords(
  raw: string,
): SessionCommandRecoveryRecord[] | null {
  let parsed: unknown;
  try {
    parsed = JSON.parse(raw);
  } catch {
    return null;
  }
  if (!Array.isArray(parsed)) return null;

  const seenKeys = new Set<string>();
  const out: SessionCommandRecoveryRecord[] = [];
  for (const entry of parsed) {
    const valid = sanitizeSessionCommandRecoveryRecord(entry);
    if (!valid) return null;
    const key = getSessionCommandRecoveryRecordKey(valid);
    if (seenKeys.has(key)) continue;
    seenKeys.add(key);
    out.push(valid);
  }
  return selectRecordsWithinLimit(out).records;
}

export function prepareSessionCommandRecoveryRecords(
  records: readonly SessionCommandRecoveryRecord[],
): { readonly serialized: string; readonly truncated: boolean } {
  const clean: SessionCommandRecoveryRecord[] = [];
  const seen = new Set<string>();
  for (const record of records) {
    const valid = sanitizeSessionCommandRecoveryRecord(record);
    if (!valid) continue;
    const key = getSessionCommandRecoveryRecordKey(valid);
    if (seen.has(key)) continue;
    seen.add(key);
    clean.push(valid);
  }
  const selected = selectRecordsWithinLimit(clean);
  return {
    serialized: JSON.stringify(selected.records),
    truncated: selected.truncated,
  };
}

export function serializeSessionCommandRecoveryRecords(
  records: readonly SessionCommandRecoveryRecord[],
): string {
  return prepareSessionCommandRecoveryRecords(records).serialized;
}

export function resolveSessionCommandStorage(
  customStorage?: KeyValueStorage | null,
): StorageAccessResult {
  return resolveStorage(customStorage);
}

export function clearSessionCommandRecoveryRecords(
  storage: KeyValueStorage | null,
): boolean {
  if (!storage) return false;
  try {
    storage.removeItem(SESSION_COMMAND_RECOVERY_STORAGE_KEY);
    return true;
  } catch {
    try {
      storage.setItem(SESSION_COMMAND_RECOVERY_STORAGE_KEY, "");
      return true;
    } catch {
      return false;
    }
  }
}

export function readSessionCommandRecoveryRecords(
  storage: KeyValueStorage | null,
): ReadSessionCommandRecoveryResult {
  if (!storage) return { kind: "unreadable" };
  let raw: string | null;
  try {
    raw = storage.getItem(SESSION_COMMAND_RECOVERY_STORAGE_KEY);
  } catch {
    return { kind: "unreadable" };
  }
  if (raw === null || raw.trim() === "") return { kind: "empty" };
  const records = parseSessionCommandRecoveryRecords(raw);
  if (!records) {
    return {
      kind: "corrupted",
      cleared: clearSessionCommandRecoveryRecords(storage),
    };
  }
  return { kind: "ok", records };
}

export function writePreparedSessionCommandRecoveryRecords(
  storage: KeyValueStorage | null,
  serialized: string,
): boolean {
  if (!storage) return false;
  try {
    if (serialized === "[]") {
      storage.removeItem(SESSION_COMMAND_RECOVERY_STORAGE_KEY);
    } else {
      storage.setItem(SESSION_COMMAND_RECOVERY_STORAGE_KEY, serialized);
    }
    return true;
  } catch {
    return false;
  }
}

export function writeSessionCommandRecoveryRecords(
  storage: KeyValueStorage | null,
  records: readonly SessionCommandRecoveryRecord[],
): { readonly ok: boolean; readonly serialized: string; readonly truncated: boolean } {
  const { serialized, truncated } = prepareSessionCommandRecoveryRecords(records);
  const ok = writePreparedSessionCommandRecoveryRecords(storage, serialized);
  return { ok, serialized, truncated };
}
