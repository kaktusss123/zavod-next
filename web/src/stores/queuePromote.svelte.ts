import type { QueuedMessage, StreamEvent } from "../gen/client.js";
import type { ZavodApi } from "../lib/api.js";
import {
  prepareStreamHistory,
  type PreparedStreamHistory,
} from "../lib/deliveryProjection.js";
import { formatQueueError } from "../lib/queuePresentation.js";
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
  restartRequired: boolean;
  attemptSeq: number;
}

const EMPTY_PROMOTES: readonly PendingQueuePromote[] = [];

/**
 * Isolated address-scoped in-memory state for atomic queue-to-steer promotions.
 * Reconciles against authoritative history via `deliveryProjection`.
 */
export class QueuePromoteStore {
  bySession = $state<Record<string, PendingQueuePromote[]>>({});

  private readonly api: ZavodApi;
  private readonly generateId: () => string;
  private readonly getRestartEpoch: (nodeId: string, sessionId: string) => number;
  private readonly onPromoteAccepted?: (nodeId: string, sessionId: string) => void;
  private nextAttemptSeq = 0;

  constructor(
    api: ZavodApi,
    options?: {
      readonly generateId?: () => string;
      readonly getRestartEpoch?: (nodeId: string, sessionId: string) => number;
      readonly onPromoteAccepted?: (nodeId: string, sessionId: string) => void;
    },
  ) {
    this.api = api;
    this.generateId = options?.generateId ?? uuidv7;
    this.getRestartEpoch = options?.getRestartEpoch ?? (() => 0);
    this.onPromoteAccepted = options?.onPromoteAccepted;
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
  }

  dismiss(nodeId: string, sessionId: string, commandId: string): void {
    const key = sessionAddressKey(nodeId, sessionId);
    const list = this.bySession[key];
    if (!list) return;
    const target = list.find((p) => p.commandId === commandId);
    if (!target || target.status === "submitting") return;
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
    opts?: {
      readonly onRequestResync?: () => void;
    },
  ): Promise<void> {
    if (!expectedTurnId) return;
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
      restartRequired: false,
      attemptSeq: ++this.nextAttemptSeq,
    };

    const list = this.bySession[key];
    if (list) {
      list.push(entry);
    } else {
      this.bySession[key] = [entry];
    }
    await this.dispatch(key, commandId, entry.attemptSeq, opts?.onRequestResync);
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
      target.status !== "uncertain"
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
    prepared?: PreparedStreamHistory | null,
  ): void {
    const key = sessionAddressKey(nodeId, sessionId);
    const list = this.bySession[key];
    if (!list || list.length === 0 || events.length === 0 || !streamId) return;

    const history =
      prepared &&
      prepared.streamId === streamId &&
      prepared.sessionId === sessionId
        ? prepared
        : prepareStreamHistory(events, streamId, sessionId);
    const scopedEvents = history.scopedEvents;
    const attempts = Array.from(history.deliveries.byInitialSeq.values());
    const directMessageCommands: Record<string, true> = Object.create(null);
    let hasDirectCommands = false;
    for (const ev of scopedEvents) {
      if (
        ev.streamId === streamId &&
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
      this.onPromoteAccepted?.(nodeId, sessionId);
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

      const outcome = classifySubmissionResponse(res, "steer");
      live.deliveryAttemptId = res.deliveryAttemptId ?? live.deliveryAttemptId;
      if (outcome.kind === "accepted" || outcome.kind === "dispatching") {
        live.status = "awaiting_sync";
        live.error = null;
        this.onPromoteAccepted?.(nodeId, sessionId);
      } else if (outcome.kind === "owner_uncertain") {
        live.status = "owner_uncertain";
        live.error = outcome.message;
      } else {
        live.status = "not_sent";
        live.error = outcome.message;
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
  }
}
