import type { NodeInfo, QueuedMessage, StreamEvent } from "../gen/client.js";
import { supportsGuardedDelivery, type ZavodApi } from "../lib/api.js";
import type { KeyValueStorage } from "../lib/firstSendRecoveryStorage.js";
import { formatQueueError } from "../lib/queuePresentation.js";
import type { SessionCommandRecoveryLedger } from "../lib/sessionCommandRecoveryLedger.svelte.js";
import { sessionAddressKey } from "../lib/sessionList.js";
import { QueuePromoteStore, type PendingQueuePromote } from "./queuePromote.svelte.js";

export type { PendingQueuePromote };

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
  attemptId: number;
}

export interface SessionQueueState {
  edits: Record<string, QueueEditEntry>;
  deleting: Record<string, QueueDeleteEntry>;
  resume: QueueResumeState;
}

export const RESUME_UNCERTAIN_ERROR =
  "Ответ на возобновление очереди потерян. Команда могла задержаться и всё ещё способна возобновить текущую очередь при получении владельцем, даже после новой паузы. Автоматический повтор не выполняется.";

export const RESUME_RECOVERED_UNCERTAIN_ERROR =
  "После перезагрузки осталась неподтверждённая команда возобновления очереди. Она могла задержаться и всё ещё способна возобновить текущую очередь при получении владельцем, даже после новой паузы. Автоматический повтор не выполняется.";

export const RESUME_STILL_PAUSED_RECONCILED_ERROR =
  "После сверки очередь всё ещё на паузе. Задержавшаяся команда возобновления всё ещё может дойти до владельца и запустить очередь при получении.";

function createEmptyResumeState(): QueueResumeState {
  return {
    busy: false,
    error: null,
    uncertain: false,
    fromStorage: false,
    restartRequired: false,
    attemptId: 0,
  };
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
    this.promote.ledger.removeUnkeyed("queue_resume", nodeId, sessionId);
    state.resume.error = null;
    state.resume.uncertain = false;
    state.resume.fromStorage = false;
    state.resume.restartRequired = false;
  }

  /**
   * Clears stale restart-required prompts for the restarted session address
   * without touching queue pause state, edits, uncertain commands, or other addresses.
   */
  clearRestartRequired(nodeId: string, sessionId: string): void {
    const state = this.bySession[sessionAddressKey(nodeId, sessionId)];
    if (state && state.resume.restartRequired && !state.resume.busy) {
      state.resume.error = null;
      state.resume.uncertain = false;
      state.resume.fromStorage = false;
      state.resume.restartRequired = false;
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
        latest.phase = "uncertain";
        latest.error = normalized.message;
      } else if (normalized.isConflict || normalized.isNotFound) {
        latest.phase = "conflict";
        latest.error = normalized.message;
        opts.onRequestResync?.();
      } else {
        latest.phase = "editing";
        latest.error = normalized.message;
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
      const latest = this.bySession[key]?.deleting[msg.id];
      // Early disappearance or a newer delete attempt supersedes this late failure.
      if (!latest || latest.attemptId !== attemptId || latest.phase !== "submitting") {
        return;
      }
      const normalized = formatQueueError(err, "delete");
      latest.phase = normalized.isUncertain ? "uncertain" : "error";
      latest.error = normalized.message;
      if (normalized.isConflict || normalized.isNotFound) {
        opts.onRequestResync?.();
      }
    }
  }

  async resumeQueue(nodeId: string, sessionId: string): Promise<void> {
    const key = sessionAddressKey(nodeId, sessionId);
    const state = this.ensureSession(key);
    if (state.resume.busy || state.resume.uncertain) return;

    const gen = this.sessionGenerations[key] ?? 0;
    const startRestartEpoch = this.getRestartEpoch(nodeId, sessionId);
    const attemptId = ++this.nextAttemptId;
    state.resume.attemptId = attemptId;
    state.resume.busy = true;
    state.resume.error = null;
    state.resume.uncertain = false;
    state.resume.fromStorage = false;
    state.resume.restartRequired = false;

    // Persist minimal unkeyed ambiguity marker BEFORE sending the HTTP request.
    this.promote.ledger.upsert({
      version: 1,
      kind: "queue_resume",
      nodeId,
      sessionId,
      status: "pending",
    });

    const isCurrent = (): boolean => {
      if ((this.sessionGenerations[key] ?? 0) !== gen) return false;
      const live = this.bySession[key]?.resume;
      return Boolean(live && live.attemptId === attemptId && live.busy);
    };

    try {
      await this.api.resumeQueue(nodeId, sessionId);
      if (!isCurrent()) return;
      const live = this.bySession[key].resume;
      this.promote.ledger.removeUnkeyed("queue_resume", nodeId, sessionId);
      live.busy = false;
      live.error = null;
      live.uncertain = false;
      live.fromStorage = false;
      live.restartRequired = false;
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
        });
        return;
      }
      this.promote.ledger.removeUnkeyed("queue_resume", nodeId, sessionId);
      // Ignore a late 409 restart_required from a request sent before a successful restart.
      if (
        normalized.isRestartRequired &&
        this.getRestartEpoch(nodeId, sessionId) !== startRestartEpoch
      ) {
        live.error = null;
        live.uncertain = false;
        live.restartRequired = false;
        return;
      }
      live.error = normalized.message;
      live.uncertain = false;
      live.restartRequired = normalized.isRestartRequired;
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
  ): void {
    const key = sessionAddressKey(nodeId, sessionId);

    this.promote.reconcileWithHistory(nodeId, sessionId, events, streamId);

    const state = this.bySession[key];
    if (!state) return;

    const byId: Record<string, QueuedMessage> = Object.create(null);
    for (const item of queue) {
      byId[item.id] = item;
    }

    // 1. Reconcile local edits.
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
          edit.error = "Другой клиент изменил запись раньше. Ваш текст сохранён.";
        } else if (edit.phase === "awaiting_sync" && isFreshSnapshot) {
          edit.phase = "conflict";
          edit.error = `После сверки в очереди осталась версия v${live.version}. Можно скопировать текст или сохранить заново.`;
        }
      } else if (edit.phase === "uncertain" && isFreshSnapshot) {
        edit.phase = "conflict";
        edit.error = !live
          ? "После сверки запись отсутствует в очереди. Ваш текст сохранён для копирования."
          : live.version > edit.baseVersion
            ? `После сверки в очереди другая версия (v${live.version}). Ваш текст сохранён.`
            : `После сверки в очереди осталась прежняя версия (v${live.version}). Можно скопировать текст или применить заново.`;
      }
    }

    // 2. Reconcile pending deletes.
    for (const [msgId, del] of Object.entries(state.deleting)) {
      const live = byId[msgId];
      if (!live) {
        delete state.deleting[msgId];
      } else if (
        (del.phase === "uncertain" || del.phase === "awaiting_sync") &&
        isFreshSnapshot
      ) {
        del.phase = "error";
        del.error = `После сверки запись осталась в очереди (v${live.version}).`;
      }
    }

    // 3. Reconcile resume state with authoritative queue pause status.
    if (
      !queuePaused &&
      (state.resume.busy ||
        state.resume.error !== null ||
        state.resume.uncertain ||
        state.resume.restartRequired)
    ) {
      this.promote.ledger.removeUnkeyed("queue_resume", nodeId, sessionId);
      state.resume.busy = false;
      state.resume.error = null;
      state.resume.uncertain = false;
      state.resume.fromStorage = false;
      state.resume.restartRequired = false;
    } else if (queuePaused && state.resume.uncertain && isFreshSnapshot) {
      state.resume.error = RESUME_STILL_PAUSED_RECONCILED_ERROR;
    }
  }

  private hydrateResumeFromLedger(): void {
    for (const rec of this.promote.ledger.getByKind("queue_resume")) {
      const state = this.ensureSession(
        sessionAddressKey(rec.nodeId, rec.sessionId),
      );
      state.resume = {
        busy: false,
        error: RESUME_RECOVERED_UNCERTAIN_ERROR,
        uncertain: true,
        fromStorage: true,
        restartRequired: false,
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
