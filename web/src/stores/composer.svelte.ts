import type { QueuedMessage, StreamEvent } from "../gen/client.js";
import {
  ApiError,
  type ValidatedSubmitInputResponse,
  type ZavodApi,
} from "../lib/api.js";
import {
  formatTurnImageLimitMessage,
  isInlineImageMime,
  MAX_TURN_INLINE_IMAGE_BYTES,
  validateInlineImageBudget,
} from "../lib/attachmentBudget.js";
import { SessionParamController } from "../lib/composerSessionParams.svelte.js";
import {
  isOptimizableImageFile,
  optimizeImageForUpload,
} from "../lib/imageOptimize.js";
import { SecretFilesStore } from "./secretFiles.svelte.js";
import {
  defaultSessionDraft,
  executeSessionSubmission,
  IDLE_SUBMISSION_FIELDS,
  reconcilePendingDraftWithHistory,
  type ComposerSubmissionHost,
  type PendingHandoffDraft,
  type SessionDraft,
} from "../lib/composerSubmissionActions.js";
import { sessionAddressKey } from "../lib/sessionList.js";
import {
  CONTINUE_MESSAGE_TEXT,
  freezePendingSubmission,
  indexSessionHistoryCommands,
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
  UPLOAD_CANCELED_MESSAGE,
  type SessionUploadItem,
} from "../lib/sessionUploads.js";
import { uuidv7 } from "../lib/uuidv7.js";

export {
  defaultSessionDraft,
  matchesSubmissionContent,
  type InputMode,
  type PendingHandoffDraft,
  type PendingSubmission,
  type SessionDraft,
};
export type { SessionUploadItem, SessionUploadStatus } from "../lib/sessionUploads.js";

export class ComposerStore {
  sessionDrafts = $state<Record<string, SessionDraft>>({});
  readonly sessionParams = new SessionParamController();
  readonly secretFiles: SecretFilesStore;

  private readonly api: ZavodApi;
  private readonly generateId: () => string;
  private readonly canRepeatCommand?: (nodeId: string, commandId: string) => boolean;
  private readonly optimizeImage: (file: File) => Promise<File>;
  private readonly optimizedFiles = new WeakSet<File>();
  private readonly sessionGenerations: Record<string, number> = Object.create(null);
  private readonly uploadControllers: Record<string, AbortController> = Object.create(null);
  private readonly uploadQueues: Record<string, Promise<void>> = Object.create(null);
  private readonly submissionHost: ComposerSubmissionHost;
  private requestSeq = 0;

  constructor(
    api: ZavodApi,
    generateId: () => string = uuidv7,
    options?: {
      readonly getRestartEpoch?: (nodeId: string, sessionId: string) => number;
      readonly canRepeatCommand?: (nodeId: string, commandId: string) => boolean;
      readonly onClarificationSettled?: (
        submission: PendingSubmission,
        result: ClarificationResult,
      ) => void;
      readonly onInputAccepted?: (nodeId: string, sessionId: string) => void;
      readonly optimizeImage?: (file: File) => Promise<File>;
    },
  ) {
    this.api = api;
    this.generateId = generateId;
    this.canRepeatCommand = options?.canRepeatCommand;
    this.optimizeImage = options?.optimizeImage ?? optimizeImageForUpload;
    this.secretFiles = new SecretFilesStore(api, generateId);
    this.submissionHost = {
      api: this.api,
      readDraft: (key) => this.sessionDrafts[key],
      writeDraft: (key, next) => {
        this.sessionDrafts[key] = next;
      },
      getGeneration: (key) => this.getSessionGeneration(key),
      getRestartEpoch: options?.getRestartEpoch,
      onClarificationSettled: options?.onClarificationSettled,
      onInputAccepted: options?.onInputAccepted,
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

  setPendingHandoff(
    nodeId: string,
    sessionId: string,
    handoff: PendingHandoffDraft,
  ): void {
    const key = sessionAddressKey(nodeId, sessionId);
    const current = this.sessionDrafts[key] ?? defaultSessionDraft();
    this.sessionDrafts[key] = {
      ...current,
      pendingHandoff: handoff,
      error: current.pendingSubmission ? current.error : null,
      errorCode: current.pendingSubmission ? current.errorCode : null,
    };
  }

  clearPendingHandoff(nodeId: string, sessionId: string): void {
    const key = sessionAddressKey(nodeId, sessionId);
    const current = this.sessionDrafts[key];
    if (!current || current.pendingHandoff === null) return;
    this.sessionDrafts[key] = {
      ...current,
      pendingHandoff: null,
      error: current.pendingSubmission ? current.error : null,
      errorCode: current.pendingSubmission ? current.errorCode : null,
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
    const clearBudgetError =
      !current.pendingSubmission && current.errorCode === "payload_too_large";
    this.sessionDrafts[key] = {
      ...current,
      uploads: current.uploads.filter(
        (u) => u.localId !== localId && u.ref?.id !== localId,
      ),
      draftEditSeq: current.draftEditSeq + 1,
      ...(clearBudgetError ? { error: null, errorCode: null } : {}),
    };
  }

  toggleSecretFile(nodeId: string, sessionId: string, secretId: string): void {
    const key = sessionAddressKey(nodeId, sessionId);
    const current = this.sessionDrafts[key] ?? defaultSessionDraft();
    const exists = current.selectedSecretFileIds.includes(secretId);
    this.sessionDrafts[key] = {
      ...current,
      selectedSecretFileIds: exists
        ? current.selectedSecretFileIds.filter((id) => id !== secretId)
        : [...current.selectedSecretFileIds, secretId],
      draftEditSeq: current.draftEditSeq + 1,
    };
  }

  removeSecretFile(nodeId: string, sessionId: string, secretId: string): void {
    const key = sessionAddressKey(nodeId, sessionId);
    const current = this.sessionDrafts[key];
    if (!current || !current.selectedSecretFileIds.includes(secretId)) return;
    this.sessionDrafts[key] = {
      ...current,
      selectedSecretFileIds: current.selectedSecretFileIds.filter((id) => id !== secretId),
      draftEditSeq: current.draftEditSeq + 1,
    };
  }

  async refreshAndPruneSecretFiles(nodeId: string, sessionId: string): Promise<void> {
    const items = await this.secretFiles.refresh(nodeId, sessionId);
    if (items === null) return;
    const key = sessionAddressKey(nodeId, sessionId);
    const current = this.sessionDrafts[key];
    if (!current || current.selectedSecretFileIds.length === 0) return;
    const next = current.selectedSecretFileIds.filter((id) => items.some((item) => item.id === id));
    if (next.length === current.selectedSecretFileIds.length) return;
    this.sessionDrafts[key] = {
      ...current,
      selectedSecretFileIds: next,
      draftEditSeq: current.draftEditSeq + 1,
    };
  }

  clearSessions(nodeId: string, removedIds: readonly string[]): void {
    if (removedIds.length === 0) return;
    this.sessionParams.clearSessions(nodeId, removedIds);
    let draftsChanged = false;
    const nextDrafts = { ...this.sessionDrafts };
    for (const sessionId of removedIds) {
      this.secretFiles.clearSession(nodeId, sessionId);
      const key = sessionAddressKey(nodeId, sessionId);
      this.abortSessionUploads(key);
      delete this.uploadQueues[key];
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
    if (!current || current.submitting) return;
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

  async uploadFiles(
    nodeId: string,
    sessionId: string,
    files: readonly File[],
  ): Promise<void> {
    if (files.length === 0) return;
    const key = sessionAddressKey(nodeId, sessionId);
    const gen = this.getSessionGeneration(key);
    const created = files.map((file) => createUploadingItem(this.generateId(), file));
    const current = this.sessionDrafts[key] ?? defaultSessionDraft();
    this.sessionDrafts[key] = {
      ...current,
      uploads: [...current.uploads, ...created],
      draftEditSeq: current.draftEditSeq + 1,
    };

    return this.enqueueSessionUpload(key, async () => {
      for (const item of created) {
        if (this.getSessionGeneration(key) !== gen) return;
        await this.runSingleUpload(key, gen, nodeId, sessionId, item.localId, "uploading");
      }
    });
  }

  cancelUpload(
    nodeId: string,
    sessionId: string,
    localId: string,
  ): void {
    const key = sessionAddressKey(nodeId, sessionId);
    const item = this.findUpload(key, localId);
    if (!item || item.status !== "uploading") return;
    const uploadKey = `${key}\u0000${localId}`;
    const controller = this.uploadControllers[uploadKey];
    if (controller) {
      controller.abort();
      return;
    }
    this.patchUpload(key, localId, (u) => ({
      ...u,
      status: "uncertain",
      error: UPLOAD_CANCELED_MESSAGE,
    }));
  }

  async reconcileUpload(
    nodeId: string,
    sessionId: string,
    localId: string,
  ): Promise<void> {
    const key = sessionAddressKey(nodeId, sessionId);
    const gen = this.getSessionGeneration(key);
    const item = this.findUpload(key, localId);
    if (!item || item.status !== "uncertain" || item.reconciling) {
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
      item.status === "integrity_conflict"
    ) {
      return;
    }
    const prevStatus = item.status;
    this.patchUpload(key, localId, (u) => ({ ...u, status: "uploading", error: null }));
    return this.enqueueSessionUpload(key, async () => {
      if (this.getSessionGeneration(key) !== gen) return;
      await this.runSingleUpload(key, gen, nodeId, sessionId, localId, prevStatus);
    });
  }

  async reuploadAsNew(
    nodeId: string,
    sessionId: string,
    localId: string,
  ): Promise<void> {
    const key = sessionAddressKey(nodeId, sessionId);
    const item = this.findUpload(key, localId);
    if (!item || !item.file || item.status === "uploading" || item.reconciling) return;
    const file = item.file;
    this.removeUpload(nodeId, sessionId, localId);
    await this.uploadFiles(nodeId, sessionId, [file]);
  }

  async submitInput(
    nodeId: string,
    sessionId: string,
    mode: InputMode = "send",
    options?: {
      readonly expectedTurnId?: string;
      readonly isBusySession?: boolean;
    },
  ): Promise<ValidatedSubmitInputResponse | null> {
    const initial = this.getDraft(nodeId, sessionId);
    if (hasIncompleteSessionUploads(initial.uploads)) return null;
    const initialAttachments = getAcceptedAttachments(initial.uploads).map((att) => ({ ...att }));
    const initialSecretFileIds = [...initial.selectedSecretFileIds];
    if (!initial.text.trim() && initialAttachments.length === 0 && initialSecretFileIds.length === 0) {
      return null;
    }
    if (!this.checkAttachmentsBudgetOrSetError(nodeId, sessionId, initialAttachments)) {
      return null;
    }

    if (initial.pendingHandoff !== null) {
      if (mode !== "send" || options?.isBusySession) {
        return null;
      }
      const ok = await this.commitPendingHandoff(nodeId, sessionId);
      if (!ok) return null;
    }

    const current = this.getDraft(nodeId, sessionId);
    if (hasIncompleteSessionUploads(current.uploads)) return null;
    const attachments = getAcceptedAttachments(current.uploads).map((att) => ({ ...att }));
    const secretFileIds = [...current.selectedSecretFileIds];
    if (!current.text.trim() && attachments.length === 0 && secretFileIds.length === 0) return null;

    return this.submitOrReplay(nodeId, sessionId, {
      mode,
      expectedTurnId: options?.expectedTurnId,
      text: current.text,
      attachments,
      secretFileIds,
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
    const initial = this.getDraft(nodeId, sessionId);
    if (
      initial.submitting ||
      initial.pendingSubmission !== null ||
      initial.outcomeUncertain ||
      hasIncompleteSessionUploads(initial.uploads)
    ) {
      return null;
    }
    if (initial.pendingHandoff !== null) {
      const ok = await this.commitPendingHandoff(nodeId, sessionId);
      if (!ok) return null;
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

  private async commitPendingHandoff(
    nodeId: string,
    sessionId: string,
  ): Promise<boolean> {
    const key = sessionAddressKey(nodeId, sessionId);
    const current = this.sessionDrafts[key];
    const handoff = current?.pendingHandoff ?? null;
    if (!current || !handoff) return true;
    if (current.submitting || current.outcomeUncertain || current.ownerUncertain) {
      return false;
    }
    if (!this.api.handoffSession) {
      this.sessionDrafts[key] = {
        ...current,
        error: "Переключение агента недоступно на этой машине.",
        errorCode: "bad_request",
      };
      return false;
    }

    const gen = this.getSessionGeneration(key);
    this.sessionDrafts[key] = {
      ...current,
      submitting: true,
      error: null,
      errorCode: null,
    };

    try {
      await this.api.handoffSession(nodeId, sessionId, {
        harness: handoff.harness,
        ...(handoff.modelId ? { modelId: handoff.modelId } : {}),
        ...(handoff.thinkingLevel ? { thinkingLevel: handoff.thinkingLevel } : {}),
        ...(handoff.serviceTier ? { serviceTier: handoff.serviceTier } : {}),
        ...(handoff.permissionMode ? { permissionMode: handoff.permissionMode } : {}),
        pauseQueue: true,
      });
    } catch (err) {
      if (this.getSessionGeneration(key) !== gen) return false;
      const latest = this.sessionDrafts[key] ?? defaultSessionDraft();
      const message =
        err instanceof Error && err.message.trim()
          ? err.message
          : "Не удалось переключить агента.";
      const errorCode = err instanceof ApiError ? err.code : "internal_error";
      this.sessionDrafts[key] = {
        ...latest,
        submitting: false,
        error: message,
        errorCode,
      };
      return false;
    }

    if (this.getSessionGeneration(key) !== gen) return false;
    const latest = this.sessionDrafts[key] ?? defaultSessionDraft();
    this.sessionDrafts[key] = {
      ...latest,
      submitting: false,
      pendingHandoff: null,
      error: null,
      errorCode: null,
    };
    return true;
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

  canRepeatPending(nodeId: string, sessionId: string): boolean {
    const current = this.getDraft(nodeId, sessionId);
    const pending = current.pendingSubmission;
    if (!pending || current.ownerUncertain) return false;
    if (
      current.deliveryAttemptId !== null &&
      !current.outcomeUncertain &&
      current.errorCode !== "node_offline"
    ) {
      return false;
    }
    return this.canRepeatCommand?.(pending.nodeId, pending.commandId) ?? true;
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
      !this.canRepeatPending(nodeId, sessionId)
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
   * Reconciles pending input commands against authoritative session queue and
   * stream events. Returns immediately in O(1) when nothing awaits sync.
   */
  reconcileWithSession(
    nodeId: string,
    sessionId: string,
    queue: readonly QueuedMessage[],
    events: readonly StreamEvent[],
  ): void {
    const key = sessionAddressKey(nodeId, sessionId);
    if (!this.sessionDrafts[key]?.pendingSubmission) return;
    const index = indexSessionHistoryCommands(sessionId, queue, events);
    reconcilePendingDraftWithHistory(this.submissionHost, key, index);
  }

  private async submitOrReplay(
    nodeId: string,
    sessionId: string,
    params: {
      readonly mode: InputMode;
      readonly expectedTurnId?: string;
      readonly text: string;
      readonly attachments: readonly PendingSubmission["attachments"][number][];
      readonly secretFileIds?: readonly string[];
      readonly fromDraft: boolean;
      readonly dialogRequestId?: string;
      readonly draftEditSeq?: number;
      readonly stopEpoch?: number;
    },
  ): Promise<ValidatedSubmitInputResponse | null> {
    const current = this.getDraft(nodeId, sessionId);
    if (current.submitting) return null;
    if (
      params.attachments.length > 0 &&
      !this.checkAttachmentsBudgetOrSetError(nodeId, sessionId, params.attachments)
    ) {
      return null;
    }
    const expectedTurnId =
      params.mode === "steer" ? params.expectedTurnId?.trim() || undefined : undefined;
    if (params.mode === "steer" && !expectedTurnId) return null;

    const pending = current.pendingSubmission;
    if (pending) {
      if (current.ownerUncertain) return null;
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
          params.secretFileIds ?? [],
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
      secretFileIds: params.secretFileIds,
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

  private abortSessionUploads(key: string): void {
    const prefix = `${key}\u0000`;
    for (const uploadKey of Object.keys(this.uploadControllers)) {
      if (uploadKey.startsWith(prefix)) {
        const controller = this.uploadControllers[uploadKey];
        delete this.uploadControllers[uploadKey];
        controller?.abort();
      }
    }
  }

  private checkAttachmentsBudgetOrSetError(
    nodeId: string,
    sessionId: string,
    attachments: readonly PendingSubmission["attachments"][number][],
  ): boolean {
    if (attachments.length === 0) return true;
    const budget = validateInlineImageBudget(
      attachments.map((att) => ({
        name: att.name,
        sizeBytes: att.sizeBytes,
        mimeType: att.mimeType,
      })),
    );
    if (budget.ok) return true;
    const key = sessionAddressKey(nodeId, sessionId);
    const latest = this.sessionDrafts[key] ?? defaultSessionDraft();
    this.sessionDrafts[key] = {
      ...latest,
      error: budget.message,
      errorCode: "payload_too_large",
    };
    return false;
  }

  private enqueueSessionUpload(
    key: string,
    task: () => Promise<void>,
  ): Promise<void> {
    const previous = this.uploadQueues[key];
    const run = previous ? previous.catch(() => {}).then(task) : task();
    let settled = false;
    const wrapped = run.finally(() => {
      settled = true;
      if (this.uploadQueues[key] === wrapped) {
        delete this.uploadQueues[key];
      }
    });
    if (!settled) {
      this.uploadQueues[key] = wrapped;
    }
    return wrapped;
  }

  private async runSingleUpload(
    key: string,
    gen: number,
    nodeId: string,
    sessionId: string,
    localId: string,
    prevStatus: SessionUploadItem["status"],
  ): Promise<void> {
    const item = this.findUpload(key, localId);
    if (!item?.file || item.status !== "uploading") return;

    let fileToUpload = item.file;
    if (isOptimizableImageFile(fileToUpload) && !this.optimizedFiles.has(fileToUpload)) {
      fileToUpload = await this.optimizeImage(fileToUpload);
      this.optimizedFiles.add(item.file);
      this.optimizedFiles.add(fileToUpload);
      if (this.getSessionGeneration(key) !== gen) return;
      const latestItem = this.findUpload(key, localId);
      if (!latestItem || latestItem.status !== "uploading") return;
      if (fileToUpload !== item.file) {
        this.patchUpload(key, localId, (u) => ({
          ...u,
          file: fileToUpload,
          name: fileToUpload.name || "Вложение",
          sizeBytes: fileToUpload.size,
          mimeType: fileToUpload.type || "application/octet-stream",
        }));
      }
    }

    const mimeType = fileToUpload.type || "application/octet-stream";
    if (isInlineImageMime(mimeType)) {
      const singleCheck = validateInlineImageBudget([
        {
          name: fileToUpload.name || "Вложение",
          sizeBytes: fileToUpload.size,
          mimeType,
        },
      ]);
      if (!singleCheck.ok) {
        this.patchUpload(key, localId, (u) => ({
          ...u,
          status: "failed",
          error: singleCheck.message,
        }));
        return;
      }

      const uploads = this.sessionDrafts[key]?.uploads ?? [];
      let existingImageBytes = 0;
      for (const existing of uploads) {
        if (
          existing.localId === localId ||
          (existing.status !== "accepted" && existing.status !== "uncertain")
        ) {
          continue;
        }
        const existingMime = existing.ref?.mimeType ?? existing.mimeType;
        if (!isInlineImageMime(existingMime)) continue;
        existingImageBytes += Math.max(0, existing.ref?.sizeBytes ?? existing.sizeBytes);
      }
      const projectedTotal = existingImageBytes + fileToUpload.size;
      if (projectedTotal > MAX_TURN_INLINE_IMAGE_BYTES) {
        this.patchUpload(key, localId, (u) => ({
          ...u,
          status: "failed",
          error: formatTurnImageLimitMessage(projectedTotal),
        }));
        return;
      }
    }

    const uploadKey = `${key}\u0000${localId}`;
    this.uploadControllers[uploadKey]?.abort();
    const controller = new AbortController();
    this.uploadControllers[uploadKey] = controller;
    try {
      const outcome = await executeSessionFileUpload(
        this.api,
        nodeId,
        sessionId,
        localId,
        fileToUpload,
        prevStatus,
        controller.signal,
      );
      if (this.getSessionGeneration(key) !== gen) return;
      this.patchUpload(key, localId, (u) =>
        outcome.ok
          ? { ...u, status: "accepted", ref: outcome.ref, error: null }
          : { ...u, status: outcome.status, error: outcome.error },
      );
    } finally {
      if (this.uploadControllers[uploadKey] === controller) {
        delete this.uploadControllers[uploadKey];
      }
    }
  }

  hasFileSearchCapability(): boolean {
    return Boolean(this.api.searchSessionFiles || this.api.searchProjectFiles);
  }

  hasHarnessCommandsCapability(): boolean {
    return Boolean(this.api.listHarnessCommands);
  }

  async searchSessionFiles(
    nodeId: string,
    sessionId: string,
    query: string,
    limit = 25,
  ): Promise<readonly import("../gen/client.js").Schemas["ProjectFileMatch"][]> {
    if (!this.api.searchSessionFiles) return [];
    const res = await this.api.searchSessionFiles(nodeId, sessionId, {
      ...(query ? { q: query } : {}),
      limit,
    });
    return res.files ?? [];
  }

  async searchProjectFiles(
    nodeId: string,
    projectPaths: readonly string[],
    query: string,
    limit = 25,
  ): Promise<readonly import("../gen/client.js").Schemas["ProjectFileMatch"][]> {
    if (!this.api.searchProjectFiles || projectPaths.length === 0) return [];
    const res = await this.api.searchProjectFiles(nodeId, {
      path: [...projectPaths],
      ...(query ? { q: query } : {}),
      limit,
    });
    return res.files ?? [];
  }

  async listHarnessCommands(
    nodeId: string,
    opts: {
      readonly harness: string;
      readonly sessionId?: string;
      readonly projectPaths?: readonly string[];
    },
  ): Promise<readonly import("../gen/client.js").Schemas["HarnessCommandItem"][] | null> {
    if (!this.api.listHarnessCommands) return null;
    const res = await this.api.listHarnessCommands(nodeId, {
      harness: opts.harness,
      ...(opts.sessionId ? { sessionId: opts.sessionId } : {}),
      ...(opts.projectPaths && opts.projectPaths.length > 0
        ? { path: [...opts.projectPaths] }
        : {}),
    });
    return res.commands ?? [];
  }
}
