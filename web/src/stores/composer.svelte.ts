import type { NodeInfo, QueuedMessage, StreamEvent } from "../gen/client.js";
import type { ValidatedSubmitInputResponse, ZavodApi } from "../lib/api.js";
import { RecoveredInputController } from "../lib/composerCommandRecovery.svelte.js";
import { SessionParamController } from "../lib/composerSessionParams.svelte.js";
import {
  defaultSessionDraft,
  executeSessionSubmission,
  IDLE_SUBMISSION_FIELDS,
  reconcileLivePendingSubmission,
  reconcilePendingDraftWithHistory,
  type ComposerSubmissionHost,
  type SessionDraft,
} from "../lib/composerSubmissionActions.js";
import type { KeyValueStorage } from "../lib/firstSendRecoveryStorage.js";
import {
  indexSessionHistoryCommands,
  type RecoveredInputCommand,
} from "../lib/sessionCommandReconciliation.js";
import { SessionCommandRecoveryLedger } from "../lib/sessionCommandRecoveryLedger.svelte.js";
import { sessionAddressKey } from "../lib/sessionList.js";
import {
  CONTINUE_MESSAGE_TEXT,
  freezePendingSubmission,
  matchesPendingSubmission,
  matchesSubmissionContent,
  type ClarificationResult,
  type InputMode,
  type PendingSubmission,
} from "../lib/sessionSubmission.js";
import {
  createUploadingItem,
  executeSessionFileUpload,
  executeSessionUploadReconcile,
  getAcceptedAttachments,
  hasIncompleteSessionUploads,
  type SessionUploadItem,
} from "../lib/sessionUploads.js";
import { uuidv7 } from "../lib/uuidv7.js";

export {
  defaultSessionDraft,
  matchesSubmissionContent,
  type InputMode,
  type PendingSubmission,
  type SessionDraft,
};
export type { RecoveredInputCommand };
export type { SessionUploadItem, SessionUploadStatus } from "../lib/sessionUploads.js";

export class ComposerStore {
  sessionDrafts = $state<Record<string, SessionDraft>>({});
  readonly sessionParams = new SessionParamController();
  readonly ledger: SessionCommandRecoveryLedger | null;

  private readonly recovered: RecoveredInputController;
  private readonly ownsLedger: boolean;
  private readonly api: ZavodApi;
  private readonly generateId: () => string;
  private readonly sessionGenerations: Record<string, number> = Object.create(null);
  private readonly submissionHost: ComposerSubmissionHost;
  private requestSeq = 0;

  constructor(
    api: ZavodApi,
    generateId: () => string = uuidv7,
    options?: {
      readonly ledger?: SessionCommandRecoveryLedger;
      readonly storage?: KeyValueStorage | null;
      readonly getRestartEpoch?: (nodeId: string, sessionId: string) => number;
      readonly onClarificationSettled?: (
        submission: PendingSubmission,
        result: ClarificationResult,
      ) => void;
    },
  ) {
    this.api = api;
    this.generateId = generateId;
    this.ownsLedger = !options?.ledger;
    this.ledger =
      options?.ledger ??
      (options && "storage" in options
        ? new SessionCommandRecoveryLedger(options.storage)
        : null);
    this.recovered = new RecoveredInputController(api, this.ledger);
    this.submissionHost = {
      api: this.api,
      ledger: this.ledger,
      readDraft: (key) => this.sessionDrafts[key],
      writeDraft: (key, next) => {
        this.sessionDrafts[key] = next;
      },
      getGeneration: (key) => this.getSessionGeneration(key),
      getRestartEpoch: options?.getRestartEpoch,
      onClarificationSettled: options?.onClarificationSettled,
    };
  }

  private getSessionGeneration(key: string): number {
    return this.sessionGenerations[key] ?? 0;
  }

  private bumpSessionGeneration(key: string): void {
    this.sessionGenerations[key] = this.getSessionGeneration(key) + 1;
  }

  getDraft(nodeId: string, sessionId: string): SessionDraft {
    return this.sessionDrafts[sessionAddressKey(nodeId, sessionId)] ?? defaultSessionDraft();
  }

  getRecoveredInputs(
    nodeId: string,
    sessionId: string,
  ): readonly RecoveredInputCommand[] {
    return this.recovered.getList(nodeId, sessionId);
  }

  hasBlockingRecoveredInputs(nodeId: string, sessionId: string): boolean {
    return this.recovered.hasBlocking(nodeId, sessionId);
  }

  setDraftText(nodeId: string, sessionId: string, text: string): void {
    const key = sessionAddressKey(nodeId, sessionId);
    const current = this.sessionDrafts[key] ?? defaultSessionDraft();
    this.sessionDrafts[key] = {
      ...current,
      text,
      draftEditSeq: current.draftEditSeq + 1,
      error: current.pendingSubmission ? current.error : null,
      errorCode: current.pendingSubmission ? current.errorCode : null,
      notSent: current.pendingSubmission ? current.notSent : false,
      restartRequired: current.pendingSubmission ? current.restartRequired : false,
    };
  }

  /**
   * Marks that Stop was requested for this session so any older in-flight
   * submission response arriving afterwards never clears the current draft.
   */
  markStopRequested(nodeId: string, sessionId: string): void {
    const key = sessionAddressKey(nodeId, sessionId);
    const current = this.sessionDrafts[key];
    if (!current) return;
    this.sessionDrafts[key] = {
      ...current,
      stopEpoch: current.stopEpoch + 1,
    };
  }

  removeUpload(nodeId: string, sessionId: string, localId: string): void {
    const key = sessionAddressKey(nodeId, sessionId);
    const current = this.sessionDrafts[key];
    if (!current) return;
    const target = current.uploads.find(
      (u) => u.localId === localId || u.ref?.id === localId,
    );
    if (!target || target.status === "uploading" || target.reconciling) return;
    this.sessionDrafts[key] = {
      ...current,
      uploads: current.uploads.filter(
        (u) => u.localId !== localId && u.ref?.id !== localId,
      ),
      draftEditSeq: current.draftEditSeq + 1,
    };
  }

  clearSessions(nodeId: string, removedIds: readonly string[]): void {
    if (removedIds.length === 0) return;
    this.sessionParams.clearSessions(nodeId, removedIds);
    this.recovered.clearSessions(nodeId, removedIds);
    if (this.ownsLedger) {
      this.ledger?.clearSessions(nodeId, removedIds);
    }
    let draftsChanged = false;
    const nextDrafts = { ...this.sessionDrafts };
    for (const sessionId of removedIds) {
      const key = sessionAddressKey(nodeId, sessionId);
      this.bumpSessionGeneration(key);
      if (key in nextDrafts) {
        delete nextDrafts[key];
        draftsChanged = true;
      }
    }
    if (draftsChanged) {
      this.sessionDrafts = nextDrafts;
    }
  }

  discardPendingSubmission(nodeId: string, sessionId: string): void {
    const key = sessionAddressKey(nodeId, sessionId);
    const current = this.sessionDrafts[key];
    if (!current || current.submitting || current.reconcilingPending) return;
    if (current.pendingSubmission) {
      this.ledger?.remove(current.pendingSubmission.commandId);
    }
    this.sessionDrafts[key] = { ...current, ...IDLE_SUBMISSION_FIELDS };
  }

  /**
   * Clears a stale restart-required rejection for the restarted address while
   * keeping the user's draft text, uploads, and any other session intact.
   */
  clearRestartRequired(nodeId: string, sessionId: string): void {
    const key = sessionAddressKey(nodeId, sessionId);
    const current = this.sessionDrafts[key];
    if (
      !current ||
      !current.restartRequired ||
      current.submitting ||
      current.pendingSubmission !== null
    ) {
      return;
    }
    this.sessionDrafts[key] = {
      ...current,
      error: null,
      errorCode: null,
      restartRequired: false,
    };
  }

  dismissRecoveredInput(
    nodeId: string,
    sessionId: string,
    commandId: string,
  ): void {
    this.recovered.dismiss(nodeId, sessionId, commandId);
  }

  async uploadFiles(
    nodeId: string,
    sessionId: string,
    files: readonly File[],
    options: { readonly supportsDedup: boolean },
  ): Promise<void> {
    if (files.length === 0) return;
    const key = sessionAddressKey(nodeId, sessionId);
    const gen = this.getSessionGeneration(key);
    const created = files.map((file) =>
      createUploadingItem(this.generateId(), file, options.supportsDedup),
    );
    const current = this.sessionDrafts[key] ?? defaultSessionDraft();
    this.sessionDrafts[key] = {
      ...current,
      uploads: [...current.uploads, ...created],
      draftEditSeq: current.draftEditSeq + 1,
    };

    for (const item of created) {
      if (this.getSessionGeneration(key) !== gen) return;
      await this.runSingleUpload(
        key,
        gen,
        nodeId,
        sessionId,
        item.localId,
        item.supportsDedup,
        "uploading",
      );
    }
  }

  async reconcileUpload(
    nodeId: string,
    sessionId: string,
    localId: string,
    nodeSupportsDedup: boolean,
  ): Promise<void> {
    const key = sessionAddressKey(nodeId, sessionId);
    const gen = this.getSessionGeneration(key);
    const item = this.findUpload(key, localId);
    if (
      !item ||
      !item.supportsDedup ||
      !nodeSupportsDedup ||
      item.status !== "uncertain" ||
      item.reconciling
    ) {
      return;
    }
    this.patchUpload(key, localId, (u) => ({
      ...u,
      reconciling: true,
      error: null,
    }));
    const res = await executeSessionUploadReconcile(this.api, nodeId, sessionId, localId);
    if (this.getSessionGeneration(key) !== gen) return;
    this.patchUpload(key, localId, (u) =>
      res.kind === "accepted"
        ? { ...u, status: "accepted", ref: res.ref, error: null, reconciling: false }
        : { ...u, status: res.kind, error: res.error, reconciling: false },
    );
  }

  async retryUpload(
    nodeId: string,
    sessionId: string,
    localId: string,
    nodeSupportsDedup: boolean,
  ): Promise<void> {
    const key = sessionAddressKey(nodeId, sessionId);
    const gen = this.getSessionGeneration(key);
    const item = this.findUpload(key, localId);
    if (
      !item ||
      !item.file ||
      item.status === "uploading" ||
      item.status === "accepted" ||
      item.reconciling ||
      item.status === "legacy_uncertain" ||
      item.status === "integrity_conflict"
    ) {
      return;
    }
    const usePut = item.supportsDedup && nodeSupportsDedup;
    // Never retry an uncertain upload without idempotent PUT support on the target node.
    if (item.status === "uncertain" && !usePut) return;
    const prevStatus = item.status;
    this.patchUpload(key, localId, (u) => ({ ...u, status: "uploading", error: null }));
    await this.runSingleUpload(key, gen, nodeId, sessionId, localId, usePut, prevStatus);
  }

  async reuploadAsNew(
    nodeId: string,
    sessionId: string,
    localId: string,
    nodeSupportsDedup: boolean,
  ): Promise<void> {
    const key = sessionAddressKey(nodeId, sessionId);
    const item = this.findUpload(key, localId);
    if (!item || !item.file || item.status === "uploading" || item.reconciling) return;
    const file = item.file;
    this.removeUpload(nodeId, sessionId, localId);
    await this.uploadFiles(nodeId, sessionId, [file], { supportsDedup: nodeSupportsDedup });
  }

  async submitInput(
    nodeId: string,
    sessionId: string,
    mode: InputMode = "send",
    options?: { readonly expectedTurnId?: string },
  ): Promise<ValidatedSubmitInputResponse | null> {
    const current = this.getDraft(nodeId, sessionId);
    if (hasIncompleteSessionUploads(current.uploads)) return null;
    const attachments = getAcceptedAttachments(current.uploads).map((att) => ({ ...att }));
    if (!current.text.trim() && attachments.length === 0) return null;

    return this.submitOrReplay(nodeId, sessionId, {
      mode,
      expectedTurnId: options?.expectedTurnId,
      text: current.text,
      attachments,
      fromDraft: true,
      draftEditSeq: current.draftEditSeq,
      stopEpoch: current.stopEpoch,
    });
  }

  /**
   * Sends exactly one visible "Продолжай" message via `/input` without touching
   * or overwriting whatever the user may type while waiting.
   */
  async submitContinue(
    nodeId: string,
    sessionId: string,
  ): Promise<ValidatedSubmitInputResponse | null> {
    const current = this.getDraft(nodeId, sessionId);
    if (
      current.submitting ||
      current.pendingSubmission !== null ||
      current.outcomeUncertain ||
      hasIncompleteSessionUploads(current.uploads) ||
      this.hasBlockingRecoveredInputs(nodeId, sessionId)
    ) {
      return null;
    }
    const submission = freezePendingSubmission({
      commandId: this.generateId(),
      nodeId,
      sessionId,
      mode: "send",
      text: CONTINUE_MESSAGE_TEXT,
      attachments: [],
      fromDraft: false,
      requestSeq: ++this.requestSeq,
    });
    return executeSessionSubmission(
      this.submissionHost,
      sessionAddressKey(nodeId, sessionId),
      submission,
    );
  }

  /**
   * Sends a separate editable clarification for an uncertain dialog through the
   * standard submission pipeline (`fromDraft: false`) so main draft text and
   * attachments stay untouched while preserving full same-key retry on drop.
   */
  async submitClarification(
    nodeId: string,
    sessionId: string,
    text: string,
    options: {
      readonly mode: InputMode;
      readonly expectedTurnId?: string;
      readonly dialogRequestId: string;
    },
  ): Promise<ValidatedSubmitInputResponse | null> {
    if (!text.trim()) return null;
    return this.submitOrReplay(nodeId, sessionId, {
      mode: options.mode,
      expectedTurnId: options.expectedTurnId,
      text,
      attachments: [],
      fromDraft: false,
      dialogRequestId: options.dialogRequestId,
    });
  }

  async retryInput(
    nodeId: string,
    sessionId: string,
  ): Promise<ValidatedSubmitInputResponse | null> {
    const current = this.getDraft(nodeId, sessionId);
    if (
      !current.pendingSubmission ||
      current.submitting ||
      current.ownerUncertain ||
      current.awaitingSync ||
      current.reconcilingPending
    ) {
      return null;
    }
    const pending = current.pendingSubmission;
    return executeSessionSubmission(
      this.submissionHost,
      sessionAddressKey(pending.nodeId, pending.sessionId),
      pending,
    );
  }

  /**
   * Reconciles pending and post-reload recovered input commands against
   * authoritative session queue and stream events. Returns immediately in O(1)
   * when no commands await reconciliation for this address.
   */
  reconcileWithSession(
    nodeId: string,
    sessionId: string,
    queue: readonly QueuedMessage[],
    events: readonly StreamEvent[],
  ): void {
    const key = sessionAddressKey(nodeId, sessionId);
    const hasPending = Boolean(this.sessionDrafts[key]?.pendingSubmission);
    const hasRecovered = this.recovered.hasAny(nodeId, sessionId);
    if (!hasPending && !hasRecovered) return;

    const index = indexSessionHistoryCommands(sessionId, queue, events);
    if (hasPending) {
      reconcilePendingDraftWithHistory(this.submissionHost, key, index);
    }
    if (hasRecovered) {
      this.recovered.reconcileWithHistoryIndex(nodeId, sessionId, index);
    }
  }

  async reconcilePendingSubmission(
    nodeId: string,
    sessionId: string,
    opts: {
      readonly node: Pick<NodeInfo, "supportsFirstSendRecovery"> | null | undefined;
      readonly onRequestResync?: () => void;
    },
  ): Promise<void> {
    await reconcileLivePendingSubmission(
      this.submissionHost,
      sessionAddressKey(nodeId, sessionId),
      nodeId,
      sessionId,
      opts,
    );
  }

  async reconcileRecoveredInput(
    nodeId: string,
    sessionId: string,
    commandId: string,
    opts: {
      readonly node: Pick<NodeInfo, "supportsFirstSendRecovery"> | null | undefined;
      readonly onRequestResync?: () => void;
    },
  ): Promise<void> {
    const key = sessionAddressKey(nodeId, sessionId);
    const gen = this.getSessionGeneration(key);
    await this.recovered.reconcile(nodeId, sessionId, commandId, {
      node: opts.node,
      isGenerationCurrent: () => this.getSessionGeneration(key) === gen,
      onRequestResync: opts.onRequestResync,
    });
  }

  private async submitOrReplay(
    nodeId: string,
    sessionId: string,
    params: {
      readonly mode: InputMode;
      readonly expectedTurnId?: string;
      readonly text: string;
      readonly attachments: readonly PendingSubmission["attachments"][number][];
      readonly fromDraft: boolean;
      readonly dialogRequestId?: string;
      readonly draftEditSeq?: number;
      readonly stopEpoch?: number;
    },
  ): Promise<ValidatedSubmitInputResponse | null> {
    const current = this.getDraft(nodeId, sessionId);
    if (current.submitting || this.hasBlockingRecoveredInputs(nodeId, sessionId)) {
      return null;
    }
    const expectedTurnId =
      params.mode === "steer" ? params.expectedTurnId?.trim() || undefined : undefined;
    if (params.mode === "steer" && !expectedTurnId) return null;

    const pending = current.pendingSubmission;
    if (pending) {
      if (
        current.ownerUncertain ||
        current.awaitingSync ||
        current.reconcilingPending
      ) {
        return null;
      }
      const isSameSource =
        pending.fromDraft === params.fromDraft &&
        (pending.dialogRequestId ?? undefined) === params.dialogRequestId;
      if (!isSameSource) return null;
      if (
        matchesPendingSubmission(
          pending,
          params.mode,
          params.text,
          params.attachments,
          expectedTurnId,
        )
      ) {
        return this.retryInput(nodeId, sessionId);
      }
      if (current.outcomeUncertain) return null;
    }

    const submission = freezePendingSubmission({
      commandId: this.generateId(),
      nodeId,
      sessionId,
      mode: params.mode,
      expectedTurnId,
      text: params.text,
      attachments: params.attachments,
      fromDraft: params.fromDraft,
      dialogRequestId: params.dialogRequestId,
      requestSeq: ++this.requestSeq,
      draftEditSeq: params.draftEditSeq,
      stopEpoch: params.stopEpoch,
    });
    return executeSessionSubmission(
      this.submissionHost,
      sessionAddressKey(nodeId, sessionId),
      submission,
    );
  }

  private findUpload(key: string, localId: string): SessionUploadItem | undefined {
    return this.sessionDrafts[key]?.uploads.find((u) => u.localId === localId);
  }

  private patchUpload(
    key: string,
    localId: string,
    updater: (item: SessionUploadItem) => SessionUploadItem,
  ): void {
    const current = this.sessionDrafts[key];
    if (!current || !current.uploads.some((u) => u.localId === localId)) return;
    this.sessionDrafts[key] = {
      ...current,
      uploads: current.uploads.map((u) => (u.localId === localId ? updater(u) : u)),
    };
  }

  private async runSingleUpload(
    key: string,
    gen: number,
    nodeId: string,
    sessionId: string,
    localId: string,
    usePut: boolean,
    prevStatus: SessionUploadItem["status"],
  ): Promise<void> {
    const item = this.findUpload(key, localId);
    if (!item?.file) return;
    const outcome = await executeSessionFileUpload(
      this.api,
      nodeId,
      sessionId,
      localId,
      item.file,
      usePut,
      prevStatus,
    );
    if (this.getSessionGeneration(key) !== gen) return;
    this.patchUpload(key, localId, (u) =>
      outcome.ok
        ? { ...u, status: "accepted", ref: outcome.ref, error: null }
        : { ...u, status: outcome.status, error: outcome.error },
    );
  }
}
