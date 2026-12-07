import type { QueuedMessage } from "../gen/client.js";
import type { SessionCommandRecoveryLedger } from "./sessionCommandRecoveryLedger.svelte.js";
import {
  makeQueueMutationRecoveryKey,
  type QueueMutationCommandRecoveryRecord,
  type QueueMutationTarget,
  type UnkeyedCommandRecoveryStatus,
} from "./sessionCommandRecoveryStorage.js";

export type QueueMutationRisk = QueueMutationCommandRecoveryRecord;

export function describeQueueMutationRisk(
  risk: QueueMutationTarget,
  opts?: { readonly hasInMemoryDraft?: boolean },
): string {
  if (risk.kind === "queue_edit") {
    const base = `Правка v${risk.msgVersion} не подтверждена. Пока версия та же, команда ещё может изменить запись.`;
    return opts?.hasInMemoryDraft
      ? `${base} Ваш текст сохранён для копирования.`
      : base;
  }
  return `Удаление v${risk.msgVersion} не подтверждено. Пока версия та же, команда ещё может удалить запись.`;
}

export function describeQueueMutationDismissNote(): string {
  return "Отказ от проверки не отменит команду. Автоповтора нет.";
}

export function getSessionQueueMutations(
  ledger: SessionCommandRecoveryLedger,
  nodeId: string,
  sessionId: string,
): QueueMutationRisk[] {
  return ledger
    .getAll()
    .filter(
      (rec): rec is QueueMutationRisk =>
        (rec.kind === "queue_edit" || rec.kind === "queue_delete") &&
        rec.nodeId === nodeId &&
        rec.sessionId === sessionId,
    );
}

export function beginQueueMutationAttempt(
  ledger: SessionCommandRecoveryLedger,
  target: QueueMutationTarget,
): boolean {
  if (ledger.get(makeQueueMutationRecoveryKey(target)) !== undefined) {
    return false;
  }
  ledger.upsert({
    version: 1,
    ...target,
    status: "pending",
  });
  return true;
}

export function markQueueMutationUncertain(
  ledger: SessionCommandRecoveryLedger,
  target: QueueMutationTarget,
): void {
  if (ledger.get(makeQueueMutationRecoveryKey(target))?.status !== "pending") {
    return;
  }
  ledger.upsert({
    version: 1,
    ...target,
    status: "uncertain",
  });
}

export function removeQueueMutationIfStatus(
  ledger: SessionCommandRecoveryLedger,
  target: QueueMutationTarget,
  expectedStatus: UnkeyedCommandRecoveryStatus,
): boolean {
  const key = makeQueueMutationRecoveryKey(target);
  if (ledger.get(key)?.status !== expectedStatus) {
    return false;
  }
  ledger.remove(key);
  return true;
}

export function reconcileQueueMutations(
  ledger: SessionCommandRecoveryLedger,
  records: readonly QueueMutationRisk[],
  byId: Readonly<Record<string, QueuedMessage>>,
): void {
  for (const record of records) {
    const live = byId[record.msgId];
    if (!live || live.version > record.msgVersion) {
      ledger.remove(makeQueueMutationRecoveryKey(record));
    }
  }
}
