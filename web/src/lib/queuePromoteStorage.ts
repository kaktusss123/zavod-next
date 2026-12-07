import {
  isSafeEntityId,
  resolveStorage,
  type KeyValueStorage,
} from "./firstSendRecoveryStorage.js";

export const QUEUE_PROMOTE_RECOVERY_STORAGE_KEY = "zavod.queuePromoteRecovery.v1";

/**
 * Minimal recovery address record stored in sessionStorage for uncertain
 * queue-to-steer promotions. Contains ONLY non-private technical identifiers;
 * never persists user text, attachments, file names, errors, or server bodies.
 */
export interface QueuePromoteRecoveryRecord {
  readonly version: 1;
  readonly nodeId: string;
  readonly sessionId: string;
  readonly commandId: string;
  readonly expectedTurnId: string;
  readonly msgId: string;
  readonly msgVersion: number;
}

const MAX_RECORDS = 64;

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function isValidVersion(value: unknown): value is number {
  return typeof value === "number" && Number.isInteger(value) && value >= 1;
}

function validateEntry(value: unknown): QueuePromoteRecoveryRecord | null {
  if (!isRecord(value) || value.version !== 1) return null;
  const { nodeId, sessionId, commandId, expectedTurnId, msgId, msgVersion } = value;
  if (
    !isSafeEntityId(nodeId) ||
    !isSafeEntityId(sessionId) ||
    !isSafeEntityId(commandId) ||
    !isSafeEntityId(expectedTurnId) ||
    !isSafeEntityId(msgId) ||
    !isValidVersion(msgVersion)
  ) {
    return null;
  }
  // Strictly allowlist serialized fields so user content can never be persisted.
  return {
    version: 1,
    nodeId,
    sessionId,
    commandId,
    expectedTurnId,
    msgId,
    msgVersion,
  };
}

export function parseQueuePromoteRecoveryRecords(
  raw: string,
): QueuePromoteRecoveryRecord[] | null {
  let parsed: unknown;
  try {
    parsed = JSON.parse(raw);
  } catch {
    return null;
  }
  if (!Array.isArray(parsed)) return null;

  const seenCommands = new Set<string>();
  const out: QueuePromoteRecoveryRecord[] = [];
  for (const entry of parsed) {
    const valid = validateEntry(entry);
    if (!valid) return null;
    if (seenCommands.has(valid.commandId)) continue;
    seenCommands.add(valid.commandId);
    out.push(valid);
    if (out.length >= MAX_RECORDS) break;
  }
  return out;
}

export function resolveQueuePromoteStorage(
  customStorage?: KeyValueStorage | null,
): KeyValueStorage | null {
  const res = resolveStorage(customStorage);
  return res.kind === "ok" ? res.storage : null;
}

export function readQueuePromoteRecoveryRecords(
  storage: KeyValueStorage | null,
): QueuePromoteRecoveryRecord[] {
  if (!storage) return [];
  let raw: string | null;
  try {
    raw = storage.getItem(QUEUE_PROMOTE_RECOVERY_STORAGE_KEY);
  } catch {
    return [];
  }
  if (raw === null || raw.trim() === "") return [];
  const parsed = parseQueuePromoteRecoveryRecords(raw);
  if (!parsed) {
    try {
      storage.removeItem(QUEUE_PROMOTE_RECOVERY_STORAGE_KEY);
    } catch {
      // Best-effort cleanup of corrupted storage.
    }
    return [];
  }
  return parsed;
}

export function writeQueuePromoteRecoveryRecords(
  storage: KeyValueStorage | null,
  records: readonly QueuePromoteRecoveryRecord[],
): boolean {
  if (!storage) return false;
  const clean: QueuePromoteRecoveryRecord[] = [];
  const seen = new Set<string>();
  for (const record of records) {
    const valid = validateEntry(record);
    if (!valid || seen.has(valid.commandId)) continue;
    seen.add(valid.commandId);
    clean.push(valid);
    if (clean.length >= MAX_RECORDS) break;
  }
  try {
    if (clean.length === 0) {
      storage.removeItem(QUEUE_PROMOTE_RECOVERY_STORAGE_KEY);
    } else {
      storage.setItem(QUEUE_PROMOTE_RECOVERY_STORAGE_KEY, JSON.stringify(clean));
    }
    return true;
  } catch {
    return false;
  }
}
