import { isSafeEntityId } from "./firstSendRecoveryStorage.js";
import type {
  QueuePromoteCommandRecoveryRecord,
  SessionCommandRecoveryRecord,
} from "./sessionCommandRecoveryStorage.js";

export interface QueuePromoteFields {
  readonly expectedTurnId: string;
  readonly msgId: string;
  readonly msgVersion: number;
}

export function isValidQueuePromoteVersion(value: unknown): value is number {
  return typeof value === "number" && Number.isInteger(value) && value >= 1;
}

/**
 * Validates and allowlists queue-promote-specific technical fields so no
 * message text, attachments, or private data can enter the shared recovery ledger.
 */
export function validateQueuePromoteFields(
  value: Record<string, unknown>,
): QueuePromoteFields | null {
  const { expectedTurnId, msgId, msgVersion } = value;
  if (
    !isSafeEntityId(expectedTurnId) ||
    !isSafeEntityId(msgId) ||
    !isValidQueuePromoteVersion(msgVersion)
  ) {
    return null;
  }
  return {
    expectedTurnId,
    msgId,
    msgVersion,
  };
}

export function isQueuePromoteRecoveryRecord(
  record: SessionCommandRecoveryRecord,
): record is QueuePromoteCommandRecoveryRecord {
  return record.kind === "queue_promote";
}
