import type { NodeInfo, QueuedMessage, StreamEvent } from "../gen/client.js";
import {
  ApiError,
  supportsFirstSendRecovery,
  supportsGuardedDelivery,
  type ZavodApi,
} from "../lib/api.js";
import {
  indexStreamDeliveries,
  normalizeScopedEvents,
} from "../lib/deliveryProjection.js";
import type { KeyValueStorage } from "../lib/firstSendRecoveryStorage.js";
import { formatQueueError } from "../lib/queuePresentation.js";
import {
  readQueuePromoteRecoveryRecords,
  resolveQueuePromoteStorage,
  writeQueuePromoteRecoveryRecords,
  type QueuePromoteRecoveryRecord,
} from "../lib/queuePromoteStorage.js";
import { sessionAddressKey } from "../lib/sessionList.js";
import { classifySubmissionResponse } from "../lib/sessionSubmission.js";
import { uuidv7 } from "../lib/uuidv7.js";

export type QueuePromoteStatus =
  | "submitting"
  | "awaiting_sync"
  | "uncertain"
  | "owner_uncertain"
  | "not_sent"
  | "rejected";

export interface PendingQueuePromote {
  commandId: string;
  nodeId: string;
  sessionId: string;
  expectedTurnId: string;
  msgId: string;
  version: number;
  text: string | null;
  status: QueuePromoteStatus;
  error: string | null;
  deliveryAttemptId: string | null;
  fromStorage: boolean;
  reconciling: boolean;
  restartRequired: boolean;
  attemptSeq: number;
}

const EMPTY_PROMOTES: readonly PendingQueuePromote[] = [];

/**
 * Isolated address-scoped state for atomic queue-to-steer promotions.
 * Stores only minimal non-private recovery keys in sessionStorage and
 * reconciles against authoritative history via `deliveryProjection`.
 */
export class QueuePromoteStore {
  bySession = $state<Record<string, PendingQueuePromote[]>>({});

  private readonly api: ZavodApi;
  private readonly generateId: () => string;
  private readonly storage: KeyValueStorage | null;
  private nextAttemptSeq = 0;

  constructor(
    api: ZavodApi,
    options?: {
      readonly generateId?: () => string;
      readonly storage?: KeyValueStorage | null;
    },
  ) {
    this.api = api;
    this.generateId = options?.generateId ?? uuidv7;
    this.storage = resolveQueuePromoteStorage(options?.storage);
    this.hydrateFromStorage();
  }

  getPromotes(nodeId: string, sessionId: string): readonly PendingQueuePromote[] {
    return this.bySession[sessionAddressKey(nodeId, sessionId)] ?? EMPTY_PROMOTES;
  }

  hasActiveForVersion(
    nodeId: string,
    sessionId: string,
    msgId: string,
    version: number,
  ): boolean {
    const list = this.bySession[sessionAddressKey(nodeId, sessionId)];
    if (!list || list.length === 0) return false;
    return list.some(
      (p) =>
        p.msgId === msgId &&
        p.version === version &&
        (p.status === "submitting" ||
          p.status === "awaiting_sync" ||
          p.status === "uncertain" ||
          p.status === "owner_uncertain"),
    );
  }

  isSubmittingForMessage(nodeId: string, sessionId: string, msgId: string): boolean {
    const list = this.bySession[sessionAddressKey(nodeId, sessionId)];
    if (!list || list.length === 0) return false;
    return list.some((p) => p.msgId === msgId && p.status === "submitting");
  }

  clearSessions(nodeId: string, removedIds: readonly string[]): void {
    if (removedIds.length === 0) return;
    let changed = false;
    for (const sessionId of removedIds) {
      const key = sessionAddressKey(nodeId, sessionId);
      if (key in this.bySession) {
        delete this.bySession[key];
        changed = true;
      }
    }
    if (changed) {
      this.persistUncertain();
    }
  }

  dismiss(nodeId: string, sessionId: string, commandId: string): void {
    const key = sessionAddressKey(nodeId, sessionId);
    const list = this.bySession[key];
    if (!list) return;
    const target = list.find((p) => p.commandId === commandId);
    if (!target || target.status === "submitting" || target.reconciling) return;
    this.remove(key, commandId);
  }

  async promote(
    nodeId: string,
    sessionId: string,
    msg: Pick<QueuedMessage, "id" | "version" | "text">,
    expectedTurnId: string,
    opts: {
      readonly node: Pick<NodeInfo, "supportsGuardedDelivery"> | null | undefined;
      readonly onRequestResync?: () => void;
    },
  ): Promise<void> {
    if (!supportsGuardedDelivery(opts.node) || !expectedTurnId) return;
    if (this.hasActiveForVersion(nodeId, sessionId, msg.id, msg.version)) return;

    const key = sessionAddressKey(nodeId, sessionId);
    const commandId = this.generateId();
    const entry: PendingQueuePromote = {
      commandId,
      nodeId,
      sessionId,
      expectedTurnId,
      msgId: msg.id,
      version: msg.version,
      text: msg.text,
      status: "submitting",
      error: null,
      deliveryAttemptId: null,
      fromStorage: false,
      reconciling: false,
      restartRequired: false,
      attemptSeq: ++this.nextAttemptSeq,
    };

    const list = this.bySession[key];
    if (list) {
      list.push(entry);
    } else {
      this.bySession[key] = [entry];
    }
    await this.dispatch(key, commandId, entry.attemptSeq, opts.onRequestResync);
  }

  async replay(
    nodeId: string,
    sessionId: string,
    commandId: string,
    opts?: {
      readonly activeRootTurnId?: string | null;
      readonly onRequestResync?: () => void;
    },
  ): Promise<void> {
    const key = sessionAddressKey(nodeId, sessionId);
    const target = this.find(key, commandId);
    if (
      !target ||
      target.nodeId !== nodeId ||
      target.sessionId !== sessionId ||
      target.status !== "uncertain" ||
      target.reconciling
    ) {
      return;
    }
    if (
      opts?.activeRootTurnId !== undefined &&
      opts.activeRootTurnId !== target.expectedTurnId
    ) {
      return;
    }

    target.attemptSeq = ++this.nextAttemptSeq;
    target.status = "submitting";
    target.error = null;
    target.restartRequired = false;
    await this.dispatch(key, commandId, target.attemptSeq, opts?.onRequestResync);
  }

  async reconcile(
    nodeId: string,
    sessionId: string,
    commandId: string,
    opts: {
      readonly node: Pick<NodeInfo, "supportsFirstSendRecovery"> | null | undefined;
      readonly onRequestResync?: () => void;
    },
  ): Promise<void> {
    const key = sessionAddressKey(nodeId, sessionId);
    const target = this.find(key, commandId);
    if (!target || target.reconciling || target.status === "submitting") return;

    const attemptSeq = target.attemptSeq;
    target.reconciling = true;
    opts.onRequestResync?.();

    if (!supportsFirstSendRecovery(opts.node)) {
      target.reconciling = false;
      return;
    }

    try {
      const receipt = await this.api.getInputReceipt(nodeId, sessionId, commandId);
      const live = this.find(key, commandId);
      // If history already confirmed the attempt, ignore late HTTP receipt so it
      // never overrides authoritative written/left_pending/rejected/uncertain facts.
      if (!live || live.attemptSeq !== attemptSeq) return;

      live.reconciling = false;
      live.deliveryAttemptId = receipt.deliveryAttemptId;
      if (receipt.deliveryState === "delivered") {
        this.remove(key, commandId);
        return;
      }
      if (receipt.deliveryState === "dispatching") {
        live.status = "awaiting_sync";
        live.error = null;
      } else if (receipt.deliveryState === "uncertain") {
        live.status = "owner_uncertain";
        live.error =
          "Владелец сообщил о неизвестном исходе уточнения. Автоматический повтор не выполняется — сверьте журнал.";
      } else {
        live.status = "not_sent";
        live.error = "Уточнение не было отправлено исполнителю.";
      }
      this.persistUncertain();
    } catch (err) {
      const live = this.find(key, commandId);
      if (!live || live.attemptSeq !== attemptSeq) return;
      live.reconciling = false;
      if (err instanceof ApiError && err.isNotFound) {
        live.error =
          "Квитанция уточнения не найдена. Сверьте историю или явно повторите тем же ключом.";
        return;
      }
      live.error = formatQueueError(err, "promote").message;
    }
  }

  /**
   * Reconciles pending promotes against authoritative stream history using
   * `deliveryProjection`. Skips history scanning completely when no promotes
   * are pending for the session.
   */
  reconcileWithHistory(
    nodeId: string,
    sessionId: string,
    events: readonly StreamEvent[],
    streamId: string,
  ): void {
    const key = sessionAddressKey(nodeId, sessionId);
    const list = this.bySession[key];
    if (!list || list.length === 0 || events.length === 0 || !streamId) return;

    const index = indexStreamDeliveries(
      normalizeScopedEvents(events, sessionId),
      streamId,
    );
    const attempts = Array.from(index.byInitialSeq.values());
    if (attempts.length === 0) return;

    let removedAny = false;
    const remaining: PendingQueuePromote[] = [];
    for (const promote of list) {
      let matchCount = 0;
      for (const attempt of attempts) {
        const byCommand = attempt.delivery.commandId === promote.commandId;
        const byAttempt =
          promote.deliveryAttemptId !== null &&
          attempt.attemptId === promote.deliveryAttemptId;
        if (byCommand || byAttempt) {
          matchCount += 1;
        }
      }
      if (matchCount === 1) {
        removedAny = true;
        continue;
      }
      remaining.push(promote);
    }

    if (removedAny) {
      if (remaining.length === 0) {
        delete this.bySession[key];
      } else {
        this.bySession[key] = remaining;
      }
      this.persistUncertain();
    }
  }

  private async dispatch(
    key: string,
    commandId: string,
    attemptSeq: number,
    onRequestResync?: () => void,
  ): Promise<void> {
    const target = this.find(key, commandId);
    if (!target || target.attemptSeq !== attemptSeq) return;

    const { nodeId, sessionId, expectedTurnId, msgId, version } = target;
    try {
      const res = await this.api.steerSession(nodeId, sessionId, commandId, {
        expectedTurnId,
        queuedMessage: { id: msgId, version },
      });
      const live = this.find(key, commandId);
      // Ignore late HTTP ACK if history already confirmed the attempt.
      if (!live || live.attemptSeq !== attemptSeq) return;

      const outcome = classifySubmissionResponse(res);
      live.deliveryAttemptId = res.deliveryAttemptId ?? live.deliveryAttemptId;
      if (outcome.kind === "accepted") {
        live.status = "awaiting_sync";
        live.error = null;
      } else if (outcome.kind === "owner_uncertain") {
        live.status = "owner_uncertain";
        live.error = outcome.message;
      } else {
        live.status = "not_sent";
        live.error = outcome.message;
      }
      this.persistUncertain();
    } catch (err) {
      const live = this.find(key, commandId);
      if (!live || live.attemptSeq !== attemptSeq) return;
      const normalized = formatQueueError(err, "promote");
      live.status = normalized.isUncertain ? "uncertain" : "rejected";
      live.error = normalized.message;
      live.restartRequired = normalized.isRestartRequired;
      this.persistUncertain();
      if (normalized.isConflict || normalized.isNotFound) {
        onRequestResync?.();
      }
    }
  }

  private find(key: string, commandId: string): PendingQueuePromote | undefined {
    return this.bySession[key]?.find((p) => p.commandId === commandId);
  }

  private remove(key: string, commandId: string): void {
    const list = this.bySession[key];
    if (!list) return;
    const next = list.filter((p) => p.commandId !== commandId);
    if (next.length === 0) {
      delete this.bySession[key];
    } else {
      this.bySession[key] = next;
    }
    this.persistUncertain();
  }

  private hydrateFromStorage(): void {
    const records = readQueuePromoteRecoveryRecords(this.storage);
    for (const rec of records) {
      const key = sessionAddressKey(rec.nodeId, rec.sessionId);
      const entry: PendingQueuePromote = {
        commandId: rec.commandId,
        nodeId: rec.nodeId,
        sessionId: rec.sessionId,
        expectedTurnId: rec.expectedTurnId,
        msgId: rec.msgId,
        version: rec.msgVersion,
        text: null,
        status: "uncertain",
        error:
          "После перезагрузки остался неподтверждённый перевод записи очереди в уточнение. Сверьте историю или повторите тем же ключом.",
        deliveryAttemptId: null,
        fromStorage: true,
        reconciling: false,
        restartRequired: false,
        attemptSeq: ++this.nextAttemptSeq,
      };
      const list = this.bySession[key];
      if (list) {
        list.push(entry);
      } else {
        this.bySession[key] = [entry];
      }
    }
  }

  private persistUncertain(): void {
    const records: QueuePromoteRecoveryRecord[] = [];
    for (const list of Object.values(this.bySession)) {
      for (const p of list) {
        if (p.status === "uncertain") {
          records.push({
            version: 1,
            nodeId: p.nodeId,
            sessionId: p.sessionId,
            commandId: p.commandId,
            expectedTurnId: p.expectedTurnId,
            msgId: p.msgId,
            msgVersion: p.version,
          });
        }
      }
    }
    writeQueuePromoteRecoveryRecords(this.storage, records);
  }
}
