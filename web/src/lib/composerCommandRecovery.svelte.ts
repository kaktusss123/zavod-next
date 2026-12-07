import type { NodeInfo } from "../gen/client.js";
import type { ZavodApi } from "./api.js";
import {
  buildInputRecoveryRecord,
  fetchInputReceiptOutcome,
  hydrateRecoveredInputCommand,
  isBlockingRecoveredInput,
  isCommandConfirmedInHistory,
  QUEUE_RECOVERED_RECONCILE_NOTE,
  supportsDirectInputReceipt,
  type HistoryCommandIndex,
  type RecoveredInputCommand,
} from "./sessionCommandReconciliation.js";
import type { SessionCommandRecoveryLedger } from "./sessionCommandRecoveryLedger.svelte.js";
import { sessionAddressKey } from "./sessionList.js";

const EMPTY_RECOVERED_INPUTS: readonly RecoveredInputCommand[] = [];

/**
 * Owns post-reload recovered input commands (`send`, `queue`, `steer`) hydrated
 * from the shared non-private tab recovery ledger.
 */
export class RecoveredInputController {
  bySession = $state<Record<string, RecoveredInputCommand[]>>({});

  private readonly api: ZavodApi;
  private readonly ledger: SessionCommandRecoveryLedger | null;

  constructor(api: ZavodApi, ledger: SessionCommandRecoveryLedger | null) {
    this.api = api;
    this.ledger = ledger;
    this.hydrate();
  }

  getList(nodeId: string, sessionId: string): readonly RecoveredInputCommand[] {
    return (
      this.bySession[sessionAddressKey(nodeId, sessionId)] ??
      EMPTY_RECOVERED_INPUTS
    );
  }

  hasAny(nodeId: string, sessionId: string): boolean {
    const list = this.bySession[sessionAddressKey(nodeId, sessionId)];
    return Boolean(list && list.length > 0);
  }

  hasBlocking(nodeId: string, sessionId: string): boolean {
    const list = this.bySession[sessionAddressKey(nodeId, sessionId)];
    return Boolean(list && list.some(isBlockingRecoveredInput));
  }

  clearSessions(nodeId: string, removedIds: readonly string[]): void {
    let changed = false;
    const next = { ...this.bySession };
    for (const sessionId of removedIds) {
      const key = sessionAddressKey(nodeId, sessionId);
      if (key in next) {
        delete next[key];
        changed = true;
      }
    }
    if (changed) {
      this.bySession = next;
    }
  }

  dismiss(nodeId: string, sessionId: string, commandId: string): void {
    const key = sessionAddressKey(nodeId, sessionId);
    const list = this.bySession[key];
    if (!list) return;
    const target = list.find((item) => item.commandId === commandId);
    if (!target || target.reconciling) return;
    this.ledger?.remove(commandId);
    const next = list.filter((item) => item.commandId !== commandId);
    if (next.length === 0) {
      const updated = { ...this.bySession };
      delete updated[key];
      this.bySession = updated;
    } else {
      this.bySession = { ...this.bySession, [key]: next };
    }
  }

  reconcileWithHistoryIndex(
    nodeId: string,
    sessionId: string,
    index: HistoryCommandIndex,
  ): void {
    const key = sessionAddressKey(nodeId, sessionId);
    const list = this.bySession[key];
    if (!list || list.length === 0) return;

    let removedAny = false;
    const remaining: RecoveredInputCommand[] = [];
    for (const rec of list) {
      if (isCommandConfirmedInHistory(index, rec.commandId, rec.deliveryAttemptId)) {
        this.ledger?.remove(rec.commandId);
        removedAny = true;
        continue;
      }
      remaining.push(rec);
    }
    if (!removedAny) return;
    if (remaining.length === 0) {
      const next = { ...this.bySession };
      delete next[key];
      this.bySession = next;
    } else {
      this.bySession = { ...this.bySession, [key]: remaining };
    }
  }

  async reconcile(
    nodeId: string,
    sessionId: string,
    commandId: string,
    opts: {
      readonly node: Pick<NodeInfo, "supportsFirstSendRecovery"> | null | undefined;
      readonly isGenerationCurrent: () => boolean;
      readonly onRequestResync?: () => void;
    },
  ): Promise<void> {
    const key = sessionAddressKey(nodeId, sessionId);
    const target = this.bySession[key]?.find((item) => item.commandId === commandId);
    if (!target || target.reconciling) return;

    if (!supportsDirectInputReceipt(target.mode)) {
      // Queue intake does not have a direct `/input-receipts/{commandId}` record;
      // reconcile solely via addressed session resync and keep the warning visible
      // until authoritative queue/history confirms `intakeCommandId`.
      opts.onRequestResync?.();
      if (!opts.isGenerationCurrent()) return;
      const live = this.bySession[key]?.find((item) => item.commandId === commandId);
      if (!live) return;
      this.patch(key, commandId, (item) => ({
        ...item,
        reconciling: false,
        legacyLimited: false,
        message: QUEUE_RECOVERED_RECONCILE_NOTE,
      }));
      return;
    }

    this.patch(key, commandId, (item) => ({ ...item, reconciling: true }));
    opts.onRequestResync?.();

    const outcome = await fetchInputReceiptOutcome(
      this.api,
      nodeId,
      sessionId,
      commandId,
      opts.node,
    );
    if (!opts.isGenerationCurrent()) return;
    const live = this.bySession[key]?.find((item) => item.commandId === commandId);
    if (!live) return;

    if (outcome.kind === "legacy") {
      this.patch(key, commandId, (item) => ({
        ...item,
        reconciling: false,
        legacyLimited: true,
        message: outcome.message,
      }));
      return;
    }
    if (outcome.kind === "receipt") {
      const { classified } = outcome;
      if (classified.persistedStatus) {
        this.ledger?.upsert(
          buildInputRecoveryRecord({
            mode: live.mode,
            nodeId: live.nodeId,
            sessionId: live.sessionId,
            commandId: live.commandId,
            expectedTurnId: live.expectedTurnId,
            dialogRequestId: live.dialogRequestId,
            status: classified.persistedStatus,
            deliveryAttemptId: classified.deliveryAttemptId,
          }),
        );
      } else {
        this.ledger?.remove(commandId);
      }
      this.patch(key, commandId, (item) => ({
        ...item,
        reconciling: false,
        status: classified.status,
        deliveryAttemptId: classified.deliveryAttemptId,
        message: classified.message,
      }));
      if (classified.status === "awaiting_sync") {
        opts.onRequestResync?.();
      }
      return;
    }
    this.patch(key, commandId, (item) => ({
      ...item,
      reconciling: false,
      status: outcome.kind === "not_found" ? "not_found_receipt" : item.status,
      message: outcome.message,
    }));
  }

  private hydrate(): void {
    if (!this.ledger) return;
    const grouped: Record<string, RecoveredInputCommand[]> = {};
    for (const kind of ["send", "queue", "steer"] as const) {
      for (const rec of this.ledger.getByKind(kind)) {
        const key = sessionAddressKey(rec.nodeId, rec.sessionId);
        const item = hydrateRecoveredInputCommand(rec);
        if (grouped[key]) {
          grouped[key].push(item);
        } else {
          grouped[key] = [item];
        }
      }
    }
    this.bySession = grouped;
  }

  private patch(
    key: string,
    commandId: string,
    updater: (item: RecoveredInputCommand) => RecoveredInputCommand,
  ): void {
    const list = this.bySession[key];
    if (!list || !list.some((item) => item.commandId === commandId)) return;
    this.bySession = {
      ...this.bySession,
      [key]: list.map((item) =>
        item.commandId === commandId ? updater(item) : item,
      ),
    };
  }
}
