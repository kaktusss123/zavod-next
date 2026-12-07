import type { NodeInfo, QueuedMessage, StreamEvent } from "../gen/client.js";
import { supportsGuardedDelivery, type ZavodApi } from "../lib/api.js";
import {
  indexStreamDeliveries,
  normalizeScopedEvents,
} from "../lib/deliveryProjection.js";
import type { KeyValueStorage } from "../lib/firstSendRecoveryStorage.js";
import { formatQueueError } from "../lib/queuePresentation.js";
import {
  fetchInputReceiptOutcome,
  INPUT_RECEIPT_AWAITING_SYNC_NOTE,
} from "../lib/sessionCommandReconciliation.js";
import { SessionCommandRecoveryLedger } from "../lib/sessionCommandRecoveryLedger.svelte.js";
import type { SessionCommandRecoveryStatus } from "../lib/sessionCommandRecoveryStorage.js";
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
  readonly ledger: SessionCommandRecoveryLedger;

  private readonly api: ZavodApi;
  private readonly ownsLedger: boolean;
  private readonly generateId: () => string;
  private readonly getRestartEpoch: (nodeId: string, sessionId: string) => number;
  private nextAttemptSeq = 0;

  constructor(
    api: ZavodApi,
    options?: {
      readonly generateId?: () => string;
      readonly ledger?: SessionCommandRecoveryLedger;
      readonly storage?: KeyValueStorage | null;
      readonly getRestartEpoch?: (nodeId: string, sessionId: string) => number;
    },
  ) {
    this.api = api;
    this.generateId = options?.generateId ?? uuidv7;
    this.getRestartEpoch = options?.getRestartEpoch ?? (() => 0);
    this.ownsLedger = !options?.ledger;
    this.ledger =
      options?.ledger ?? new SessionCommandRecoveryLedger(options?.storage);
    this.hydrateFromLedger();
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
    for (const sessionId of removedIds) {
      const key = sessionAddressKey(nodeId, sessionId);
      if (key in this.bySession) {
        delete this.bySession[key];
      }
    }
    if (this.ownsLedger) {
      this.ledger.clearSessions(nodeId, removedIds);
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

  clearRestartRequired(nodeId: string, sessionId: string): void {
    const key = sessionAddressKey(nodeId, sessionId);
    const list = this.bySession[key];
    if (!list || list.length === 0) return;
    const next = list.filter((p) => !(p.restartRequired && p.status === "rejected"));
    if (next.length === list.length) return;
    if (next.length === 0) {
      delete this.bySession[key];
    } else {
      this.bySession[key] = next;
    }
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
    // Persist address and idempotency key BEFORE sending the HTTP request.
    this.persistEntry(entry);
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
    // Keep the persisted record intact during explicit replay until a proven outcome.
    this.persistEntry(target);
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

    const outcome = await fetchInputReceiptOutcome(
      this.api,
      nodeId,
      sessionId,
      commandId,
      opts.node,
    );
    const live = this.find(key, commandId);
    // If history already confirmed the attempt, ignore late HTTP receipt so it
    // never overrides authoritative written/left_pending/rejected/uncertain facts.
    if (!live || live.attemptSeq !== attemptSeq) return;

    live.reconciling = false;
    if (outcome.kind === "receipt") {
      const { classified } = outcome;
      live.deliveryAttemptId = classified.deliveryAttemptId;
      live.status = classified.status;
      live.error = classified.message;
      if (classified.persistedStatus) {
        this.persistEntry(live);
      } else {
        this.ledger.remove(commandId);
      }
      if (classified.status === "awaiting_sync") {
        opts.onRequestResync?.();
      }
      return;
    }
    live.error = outcome.message;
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

    const scopedEvents = normalizeScopedEvents(events, sessionId);
    const index = indexStreamDeliveries(scopedEvents, streamId);
    const attempts = Array.from(index.byInitialSeq.values());
    const directMessageCommands: Record<string, true> = Object.create(null);
    let hasDirectCommands = false;
    for (const ev of scopedEvents) {
      if (
        ev.payload.kind === "message" &&
        ev.payload.role === "user" &&
        ev.payload.commandId &&
        !ev.payload.deliveryAttemptId
      ) {
        directMessageCommands[ev.payload.commandId] = true;
        hasDirectCommands = true;
      }
    }
    if (attempts.length === 0 && !hasDirectCommands) return;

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
      if (
        matchCount === 1 ||
        (matchCount === 0 && promote.commandId in directMessageCommands)
      ) {
        this.ledger.remove(promote.commandId);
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
    const startRestartEpoch = this.getRestartEpoch(nodeId, sessionId);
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
        this.persistEntry(live);
      } else if (outcome.kind === "owner_uncertain") {
        live.status = "owner_uncertain";
        live.error = outcome.message;
        this.persistEntry(live);
      } else {
        live.status = "not_sent";
        live.error = outcome.message;
        this.ledger.remove(commandId);
      }
    } catch (err) {
      const live = this.find(key, commandId);
      if (!live || live.attemptSeq !== attemptSeq) return;
      const normalized = formatQueueError(err, "promote");
      if (
        normalized.isRestartRequired &&
        this.getRestartEpoch(nodeId, sessionId) !== startRestartEpoch
      ) {
        this.remove(key, commandId);
        return;
      }
      live.status = normalized.isUncertain ? "uncertain" : "rejected";
      live.error = normalized.message;
      live.restartRequired = normalized.isRestartRequired;
      if (normalized.isUncertain) {
        this.persistEntry(live);
      } else {
        this.ledger.remove(commandId);
      }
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
    this.ledger.remove(commandId);
  }

  private hydrateFromLedger(): void {
    const records = this.ledger.getByKind("queue_promote");
    for (const rec of records) {
      const key = sessionAddressKey(rec.nodeId, rec.sessionId);
      const status: QueuePromoteStatus =
        rec.status === "owner_uncertain"
          ? "owner_uncertain"
          : rec.status === "awaiting_sync"
            ? "awaiting_sync"
            : "uncertain";
      const error =
        status === "owner_uncertain"
          ? "После перезагрузки остался неизвестный исход перевода очереди на стороне владельца. Автоматический повтор не выполняется — сверьте журнал."
          : status === "awaiting_sync"
            ? INPUT_RECEIPT_AWAITING_SYNC_NOTE
            : "После перезагрузки остался неподтверждённый перевод записи очереди в уточнение. Сверьте историю или повторите тем же ключом.";
      const entry: PendingQueuePromote = {
        commandId: rec.commandId,
        nodeId: rec.nodeId,
        sessionId: rec.sessionId,
        expectedTurnId: rec.expectedTurnId,
        msgId: rec.msgId,
        version: rec.msgVersion,
        text: null,
        status,
        error,
        deliveryAttemptId: rec.deliveryAttemptId ?? null,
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

  private persistEntry(entry: PendingQueuePromote): void {
    const status: SessionCommandRecoveryStatus =
      entry.status === "submitting"
        ? "pending"
        : entry.status === "awaiting_sync"
          ? "awaiting_sync"
          : entry.status === "owner_uncertain"
            ? "owner_uncertain"
            : "uncertain";
    this.ledger.upsert({
      version: 1,
      kind: "queue_promote",
      nodeId: entry.nodeId,
      sessionId: entry.sessionId,
      commandId: entry.commandId,
      expectedTurnId: entry.expectedTurnId,
      msgId: entry.msgId,
      msgVersion: entry.version,
      status,
      ...(entry.deliveryAttemptId
        ? { deliveryAttemptId: entry.deliveryAttemptId }
        : {}),
    });
  }
}
