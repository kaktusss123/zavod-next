import type { NodeCursor, NodeInfo, QueuedMessage, StreamEvent } from "../gen/client.js";
import {
  supportsGuardedDelivery,
  supportsGuardedResume,
  type ZavodApi,
} from "../lib/api.js";
import type { KeyValueStorage } from "../lib/firstSendRecoveryStorage.js";
import {
  formatQueueError,
  isValidResumeCursor,
  RESUME_LEGACY_RECOVERED_UNCERTAIN_ERROR,
  RESUME_LEGACY_STILL_PAUSED_RECONCILED_ERROR,
  RESUME_RECOVERED_UNCERTAIN_ERROR,
  RESUME_STILL_PAUSED_RECONCILED_ERROR,
  RESUME_UNCERTAIN_ERROR,
} from "../lib/queuePresentation.js";
import {
  beginQueueMutationAttempt,
  getSessionQueueMutations,
  markQueueMutationUncertain,
  reconcileQueueMutations,
  removeQueueMutationIfStatus,
  type QueueMutationRisk,
} from "../lib/queueMutationRecovery.svelte.js";
import type { SessionCommandRecoveryLedger } from "../lib/sessionCommandRecoveryLedger.svelte.js";
import {
  makeQueueMutationRecoveryKey,
  type QueueMutationTarget,
} from "../lib/sessionCommandRecoveryStorage.js";
import { sessionAddressKey } from "../lib/sessionList.js";
import { QueuePromoteStore, type PendingQueuePromote } from "./queuePromote.svelte.js";

export type { PendingQueuePromote, QueueMutationRisk };

export type QueueEditPhase =
  | "editing"
  | "submitting"
  | "awaiting_sync"
  | "uncertain"
  | "conflict";

export interface QueueEditEntry {
  msgId: string;
  baseVersion: number;
  text: string;
  phase: QueueEditPhase;
  error: string | null;
  attemptId: number;
}

export interface QueueDeleteEntry {
  msgId: string;
  version: number;
  phase: "submitting" | "awaiting_sync" | "uncertain" | "error";
  error: string | null;
  attemptId: number;
}

export interface QueueResumeState {
  busy: boolean;
  error: string | null;
  uncertain: boolean;
  fromStorage: boolean;
  restartRequired: boolean;
  guardedCursor: NodeCursor | null;
  attemptId: number;
}

export interface SessionQueueState {
  edits: Record<string, QueueEditEntry>;
  deleting: Record<string, QueueDeleteEntry>;
  resume: QueueResumeState;
}

function createEmptyResumeState(): QueueResumeState {
  return {
    busy: false,
    error: null,
    uncertain: false,
    fromStorage: false,
    restartRequired: false,
    guardedCursor: null,
    attemptId: 0,
  };
}

function resetResumeState(resume: QueueResumeState): void {
  resume.busy = false;
  resume.error = null;
  resume.uncertain = false;
  resume.fromStorage = false;
  resume.restartRequired = false;
  resume.guardedCursor = null;
}

export function emptySessionQueueState(): SessionQueueState {
  return {
    edits: {},
    deleting: {},
    resume: createEmptyResumeState(),
  };
}

/**
 * Address-scoped client state for feed-integrated queue operations:
 * single local edit per (address, msgId), versioned deletes, and queue resume.
 * Atomic promote-to-steer recovery is separated in `this.promote`.
 *
 * Authoritative queue state always comes from ordered WS events and snapshots.
 */
export class QueueStore {
  bySession = $state<Record<string, SessionQueueState>>({});
  readonly promote: QueuePromoteStore;

  private readonly api: ZavodApi;
  private readonly getRestartEpoch: (nodeId: string, sessionId: string) => number;
  private readonly sessionGenerations: Record<string, number> = Object.create(null);
  private nextAttemptId = 0;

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
    this.getRestartEpoch = options?.getRestartEpoch ?? (() => 0);
    this.promote = new QueuePromoteStore(api, options);
    this.hydrateResumeFromLedger();
  }

  getState(nodeId: string, sessionId: string): SessionQueueState {
    return this.bySession[sessionAddressKey(nodeId, sessionId)] ?? emptySessionQueueState();
  }

  getMutationRisks(nodeId: string, sessionId: string): QueueMutationRisk[] {
    return getSessionQueueMutations(this.promote.ledger, nodeId, sessionId).filter(
      (rec) => rec.status === "uncertain",
    );
  }

  dismissMutationRisk(target: QueueMutationTarget): boolean {
    const dismissed = removeQueueMutationIfStatus(
      this.promote.ledger,
      target,
      "uncertain",
    );
    if (dismissed && target.kind === "queue_edit") {
      const edit =
        this.bySession[sessionAddressKey(target.nodeId, target.sessionId)]?.edits[
          target.msgId
        ];
      if (edit?.phase === "uncertain" && edit.baseVersion === target.msgVersion) {
        edit.phase = "editing";
        edit.error = null;
      }
    }
    return dismissed;
  }

  clearSessions(nodeId: string, removedIds: readonly string[]): void {
    if (removedIds.length === 0) return;
    this.promote.clearSessions(nodeId, removedIds);
    this.promote.ledger.clearSessions(nodeId, removedIds);
    for (const sessionId of removedIds) {
      const key = sessionAddressKey(nodeId, sessionId);
      this.sessionGenerations[key] = (this.sessionGenerations[key] ?? 0) + 1;
      delete this.bySession[key];
    }
  }

  startEdit(nodeId: string, sessionId: string, msg: QueuedMessage): void {
    const state = this.ensureSession(sessionAddressKey(nodeId, sessionId));
    const existing = state.edits[msg.id];
    if (existing?.phase === "submitting") return;
    if (
      !existing &&
      this.promote.ledger.get(
        makeQueueMutationRecoveryKey({
          kind: "queue_edit",
          nodeId,
          sessionId,
          msgId: msg.id,
          msgVersion: msg.version,
        }),
      ) !== undefined
    ) {
      return;
    }
    state.edits[msg.id] = {
      msgId: msg.id,
      baseVersion: msg.version,
      text: existing ? existing.text : msg.text,
      phase: "editing",
      error: null,
      attemptId: 0,
    };
  }

  setEditText(nodeId: string, sessionId: string, msgId: string, text: string): void {
    const edit = this.bySession[sessionAddressKey(nodeId, sessionId)]?.edits[msgId];
    if (!edit || edit.phase !== "editing") return;
    edit.text = text;
    edit.error = null;
  }

  rebaseEdit(
    nodeId: string,
    sessionId: string,
    msg: Pick<QueuedMessage, "id" | "version">,
  ): void {
    const edit = this.bySession[sessionAddressKey(nodeId, sessionId)]?.edits[msg.id];
    if (!edit || edit.phase === "submitting") return;
    edit.baseVersion = msg.version;
    edit.phase = "editing";
    edit.error = null;
    edit.attemptId = 0;
  }

  cancelEdit(nodeId: string, sessionId: string, msgId: string): void {
    const state = this.bySession[sessionAddressKey(nodeId, sessionId)];
    const edit = state?.edits[msgId];
    if (!edit || edit.phase === "submitting") return;
    delete state.edits[msgId];
  }

  dismissDeleteError(nodeId: string, sessionId: string, msgId: string): void {
    const state = this.bySession[sessionAddressKey(nodeId, sessionId)];
    const del = state?.deleting[msgId];
    if (!del || del.phase === "submitting") return;
    delete state.deleting[msgId];
  }

  dismissResumeError(nodeId: string, sessionId: string): void {
    const state = this.bySession[sessionAddressKey(nodeId, sessionId)];
    if (!state || state.resume.busy) return;
    this.clearResumeState(nodeId, sessionId, state);
  }

  /**
   * Clears stale restart-required prompts for the restarted session address
   * without touching queue pause state, edits, uncertain commands, or other addresses.
   */
  clearRestartRequired(nodeId: string, sessionId: string): void {
    const state = this.bySession[sessionAddressKey(nodeId, sessionId)];
    if (state && state.resume.restartRequired && !state.resume.busy) {
      this.clearResumeState(nodeId, sessionId, state, false);
    }
    this.promote.clearRestartRequired(nodeId, sessionId);
  }

  async saveEdit(
    nodeId: string,
    sessionId: string,
    msgId: string,
    opts: {
      readonly node: Pick<NodeInfo, "supportsGuardedDelivery"> | null | undefined;
      readonly allowEmptyText?: boolean;
      readonly onRequestResync?: () => void;
    },
  ): Promise<void> {
    if (!supportsGuardedDelivery(opts.node)) return;
    const key = sessionAddressKey(nodeId, sessionId);
    const edit = this.bySession[key]?.edits[msgId];
    if (!edit || edit.phase !== "editing") return;
    if (!edit.text.trim() && !opts.allowEmptyText) return;

    const frozenVersion = edit.baseVersion;
    const frozenText = edit.text;
    const target: QueueMutationTarget = {
      kind: "queue_edit",
      nodeId,
      sessionId,
      msgId,
      msgVersion: frozenVersion,
    };
    if (!beginQueueMutationAttempt(this.promote.ledger, target)) return;

    const attemptId = ++this.nextAttemptId;

    edit.attemptId = attemptId;
    edit.phase = "submitting";
    edit.error = null;

    try {
      await this.api.updateQueuedMessageVersion(
        nodeId,
        sessionId,
        msgId,
        frozenVersion,
        frozenText,
      );
      const state = this.bySession[key];
      const latest = state?.edits[msgId];
      // If WS already confirmed/conflicted the edit or a newer attempt started before HTTP returned, ignore.
      if (
        !state ||
        !latest ||
        latest.attemptId !== attemptId ||
        latest.phase !== "submitting"
      ) {
        return;
      }
      latest.phase = "awaiting_sync";
      latest.error = null;
    } catch (err) {
      const latest = this.bySession[key]?.edits[msgId];
      if (!latest || latest.attemptId !== attemptId || latest.phase !== "submitting") {
        return;
      }
      const normalized = formatQueueError(err, "edit");
      if (normalized.isUncertain) {
        markQueueMutationUncertain(this.promote.ledger, target);
        latest.phase = "uncertain";
        latest.error = null;
      } else {
        removeQueueMutationIfStatus(this.promote.ledger, target, "pending");
        if (normalized.isConflict || normalized.isNotFound) {
          latest.phase = "conflict";
          latest.error = normalized.message;
          opts.onRequestResync?.();
        } else {
          latest.phase = "editing";
          latest.error = normalized.message;
        }
      }
    }
  }

  async deleteItem(
    nodeId: string,
    sessionId: string,
    msg: Pick<QueuedMessage, "id" | "version">,
    opts: {
      readonly node: Pick<NodeInfo, "supportsGuardedDelivery"> | null | undefined;
      readonly onRequestResync?: () => void;
    },
  ): Promise<void> {
    if (!supportsGuardedDelivery(opts.node)) return;
    const key = sessionAddressKey(nodeId, sessionId);
    const state = this.ensureSession(key);
    const existing = state.deleting[msg.id];
    if (existing?.phase === "submitting") return;

    const target: QueueMutationTarget = {
      kind: "queue_delete",
      nodeId,
      sessionId,
      msgId: msg.id,
      msgVersion: msg.version,
    };
    if (!beginQueueMutationAttempt(this.promote.ledger, target)) return;

    const attemptId = ++this.nextAttemptId;
    state.deleting[msg.id] = {
      msgId: msg.id,
      version: msg.version,
      phase: "submitting",
      error: null,
      attemptId,
    };

    try {
      await this.api.deleteQueuedMessageVersion(nodeId, sessionId, msg.id, msg.version);
      const liveState = this.bySession[key];
      const latest = liveState?.deleting[msg.id];
      if (
        !liveState ||
        !latest ||
        latest.attemptId !== attemptId ||
        latest.phase !== "submitting"
      ) {
        return;
      }
      latest.phase = "awaiting_sync";
      latest.error = null;
    } catch (err) {
      const liveState = this.bySession[key];
      const latest = liveState?.deleting[msg.id];
      // Early disappearance, version change, or a newer delete attempt supersedes this late failure.
      if (!liveState || !latest || latest.attemptId !== attemptId || latest.phase !== "submitting") {
        return;
      }
      const normalized = formatQueueError(err, "delete");
      if (normalized.isUncertain) {
        markQueueMutationUncertain(this.promote.ledger, target);
        delete liveState.deleting[msg.id];
        return;
      }
      removeQueueMutationIfStatus(this.promote.ledger, target, "pending");
      latest.phase = "error";
      latest.error = normalized.message;
      if (normalized.isConflict || normalized.isNotFound) {
        opts.onRequestResync?.();
      }
    }
  }

  async resumeQueue(
    nodeId: string,
    sessionId: string,
    cursor: NodeCursor | null | undefined,
    opts: {
      readonly node: Pick<NodeInfo, "supportsGuardedResume"> | null | undefined;
      readonly onRequestResync?: () => void;
    },
  ): Promise<void> {
    if (!supportsGuardedResume(opts.node) || !isValidResumeCursor(cursor)) return;
    const key = sessionAddressKey(nodeId, sessionId);
    const state = this.ensureSession(key);
    if (state.resume.busy || state.resume.uncertain) return;

    const frozenCursor: NodeCursor = {
      nodeEpoch: cursor.nodeEpoch,
      seq: cursor.seq,
    };
    const gen = this.sessionGenerations[key] ?? 0;
    const startRestartEpoch = this.getRestartEpoch(nodeId, sessionId);
    const attemptId = ++this.nextAttemptId;
    resetResumeState(state.resume);
    state.resume.attemptId = attemptId;
    state.resume.busy = true;
    state.resume.guardedCursor = frozenCursor;

    // Persist minimal unkeyed ambiguity marker with technical cursor BEFORE sending HTTP.
    this.promote.ledger.upsert({
      version: 1,
      kind: "queue_resume",
      nodeId,
      sessionId,
      status: "pending",
      nodeEpoch: frozenCursor.nodeEpoch,
      seq: frozenCursor.seq,
    });

    const isCurrent = (): boolean => {
      if ((this.sessionGenerations[key] ?? 0) !== gen) return false;
      const live = this.bySession[key]?.resume;
      return Boolean(live && live.attemptId === attemptId && live.busy);
    };

    try {
      await this.api.resumeQueueGuarded(nodeId, sessionId, frozenCursor);
      if (!isCurrent()) return;
      this.clearResumeState(nodeId, sessionId, this.bySession[key]);
    } catch (err) {
      if (!isCurrent()) return;
      const live = this.bySession[key].resume;
      const normalized = formatQueueError(err, "resume");
      live.busy = false;
      if (normalized.isUncertain) {
        live.error = RESUME_UNCERTAIN_ERROR;
        live.uncertain = true;
        live.restartRequired = false;
        this.promote.ledger.upsert({
          version: 1,
          kind: "queue_resume",
          nodeId,
          sessionId,
          status: "uncertain",
          nodeEpoch: frozenCursor.nodeEpoch,
          seq: frozenCursor.seq,
        });
        return;
      }
      this.promote.ledger.removeUnkeyed("queue_resume", nodeId, sessionId);
      live.guardedCursor = null;
      // Ignore a late 409 restart_required from a request sent before a successful restart.
      if (
        normalized.isRestartRequired &&
        this.getRestartEpoch(nodeId, sessionId) !== startRestartEpoch
      ) {
        resetResumeState(live);
        return;
      }
      live.error = normalized.message;
      live.uncertain = false;
      live.restartRequired = normalized.isRestartRequired;
      if (normalized.isConflict && !normalized.isRestartRequired) {
        opts.onRequestResync?.();
      }
    }
  }

  /**
   * Reconciles pending edits, deletes, promotes, and resume state against
   * authoritative WS queue/event state for the same `(nodeId, sessionId)`.
   * `isFreshSnapshot` must be true only when a full snapshot or history page
   * sequence just finished for this exact address.
   */
  reconcileWithSession(
    nodeId: string,
    sessionId: string,
    queue: readonly QueuedMessage[],
    events: readonly StreamEvent[],
    streamId: string,
    queuePaused: boolean,
    isFreshSnapshot = false,
    cursor?: NodeCursor,
    isAuthoritativeQueue = true,
  ): void {
    const key = sessionAddressKey(nodeId, sessionId);

    this.promote.reconcileWithHistory(nodeId, sessionId, events, streamId);

    const state = this.bySession[key];
    const mutationRecords = isAuthoritativeQueue
      ? getSessionQueueMutations(this.promote.ledger, nodeId, sessionId)
      : [];
    if (!state && mutationRecords.length === 0) return;

    const byId: Record<string, QueuedMessage> = Object.create(null);
    for (const item of queue) {
      byId[item.id] = item;
    }

    if (mutationRecords.length > 0) {
      reconcileQueueMutations(this.promote.ledger, mutationRecords, byId);
    }
    if (!state) return;

    // 1. Reconcile local edits.
    if (isAuthoritativeQueue) {
      for (const [msgId, edit] of Object.entries(state.edits)) {
        const live = byId[msgId];
        if (
          edit.phase === "submitting" ||
          edit.phase === "awaiting_sync" ||
          edit.phase === "uncertain"
        ) {
          if (live && live.version > edit.baseVersion && live.text === edit.text) {
            delete state.edits[msgId];
            continue;
          }
        }

        if (edit.phase === "submitting" || edit.phase === "awaiting_sync") {
          if (!live) {
            edit.phase = "conflict";
            edit.error =
              "Запись исчезла из очереди во время сохранения. Ваш текст сохранён для копирования.";
          } else if (live.version > edit.baseVersion && live.text !== edit.text) {
            edit.phase = "conflict";
            edit.error = `Запись обновилась до v${live.version} с другим текстом. Ваш текст сохранён.`;
          } else if (edit.phase === "awaiting_sync" && isFreshSnapshot) {
            removeQueueMutationIfStatus(
              this.promote.ledger,
              {
                kind: "queue_edit",
                nodeId,
                sessionId,
                msgId,
                msgVersion: edit.baseVersion,
              },
              "pending",
            );
            edit.phase = "conflict";
            edit.error = `После сверки в очереди осталась версия v${live.version}. Можно скопировать текст или сохранить заново.`;
          }
        } else if (edit.phase === "uncertain") {
          if (!live) {
            edit.phase = "conflict";
            edit.error = `Запись исчезла из очереди — прежняя правка v${edit.baseVersion} больше не сработает. Ваш текст сохранён для копирования.`;
          } else if (live.version > edit.baseVersion) {
            edit.phase = "conflict";
            edit.error = `Запись обновилась до v${live.version} — прежняя правка v${edit.baseVersion} больше не сработает. Ваш текст сохранён для копирования.`;
          }
        }
      }

      // 2. Reconcile pending deletes.
      for (const [msgId, del] of Object.entries(state.deleting)) {
        const live = byId[msgId];
        if (!live || live.version > del.version) {
          delete state.deleting[msgId];
        } else if (del.phase === "awaiting_sync" && isFreshSnapshot) {
          removeQueueMutationIfStatus(
            this.promote.ledger,
            {
              kind: "queue_delete",
              nodeId,
              sessionId,
              msgId,
              msgVersion: del.version,
            },
            "pending",
          );
          del.phase = "error";
          del.error = `После сверки запись осталась в очереди (v${live.version}).`;
        }
      }
    }

    // 3. Reconcile resume state with authoritative queue pause status and cursor/events.
    // Never resolve an in-flight HTTP request from WS alone (do not attribute another
    // client's activity as our own command's success).
    // Legacy uncertain markers without a guarded cursor keep their late-arrival risk
    // across unpause until explicitly dismissed, because an unguarded request can still
    // clear a subsequent pause.
    if (!state.resume.busy) {
      const guarded = state.resume.guardedCursor;
      const isLegacyUncertain = state.resume.uncertain && guarded === null;
      const supersededByEpoch = Boolean(
        guarded && cursor && cursor.nodeEpoch !== guarded.nodeEpoch,
      );
      const supersededByEvent = Boolean(
        guarded &&
          events.some(
            (ev) =>
              ev.sessionId === sessionId &&
              ev.seq > guarded.seq &&
              (ev.payload.kind === "session" || ev.payload.kind === "queue"),
          ),
      );
      if (
        !queuePaused &&
        !isLegacyUncertain &&
        (state.resume.error !== null ||
          state.resume.uncertain ||
          state.resume.restartRequired)
      ) {
        this.clearResumeState(nodeId, sessionId, state);
      } else if (queuePaused && state.resume.uncertain) {
        if (supersededByEpoch || supersededByEvent) {
          this.clearResumeState(nodeId, sessionId, state);
        } else if (isFreshSnapshot) {
          state.resume.error = guarded
            ? RESUME_STILL_PAUSED_RECONCILED_ERROR
            : RESUME_LEGACY_STILL_PAUSED_RECONCILED_ERROR;
        }
      }
    }
  }

  private clearResumeState(
    nodeId: string,
    sessionId: string,
    state: SessionQueueState,
    removeFromLedger = true,
  ): void {
    if (removeFromLedger) {
      this.promote.ledger.removeUnkeyed("queue_resume", nodeId, sessionId);
    }
    resetResumeState(state.resume);
  }

  private hydrateResumeFromLedger(): void {
    for (const rec of this.promote.ledger.getByKind("queue_resume")) {
      const state = this.ensureSession(
        sessionAddressKey(rec.nodeId, rec.sessionId),
      );
      const guardedCursor =
        rec.nodeEpoch !== undefined && rec.seq !== undefined
          ? { nodeEpoch: rec.nodeEpoch, seq: rec.seq }
          : null;
      state.resume = {
        busy: false,
        error: guardedCursor
          ? RESUME_RECOVERED_UNCERTAIN_ERROR
          : RESUME_LEGACY_RECOVERED_UNCERTAIN_ERROR,
        uncertain: true,
        fromStorage: true,
        restartRequired: false,
        guardedCursor,
        attemptId: ++this.nextAttemptId,
      };
    }
  }

  private ensureSession(key: string): SessionQueueState {
    if (!this.bySession[key]) {
      this.bySession[key] = emptySessionQueueState();
    }
    return this.bySession[key];
  }
}
