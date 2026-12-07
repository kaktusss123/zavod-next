import type { Schemas } from "../gen/client.js";
import {
  type ApiErrorCode,
  type ValidatedSubmitInputResponse,
  type ZavodApi,
} from "../lib/api.js";
import { SessionParamController } from "../lib/composerSessionParams.svelte.js";
import {
  classifySubmissionResponse,
  CONTINUE_MESSAGE_TEXT,
  dispatchSessionSubmission,
  freezePendingSubmission,
  matchesPendingSubmission,
  matchesSubmissionContent,
  normalizeSubmissionError,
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

export { matchesSubmissionContent, type InputMode, type PendingSubmission };
export type { SessionUploadItem, SessionUploadStatus } from "../lib/sessionUploads.js";

export interface SessionDraft {
  text: string;
  uploads: SessionUploadItem[];
  pendingSubmission: PendingSubmission | null;
  submitting: boolean;
  error: string | null;
  errorCode: ApiErrorCode | null;
  outcomeUncertain: boolean;
  ownerUncertain: boolean;
  notSent: boolean;
  restartRequired: boolean;
  stopEpoch: number;
}

export interface DialogDraft {
  answer: Record<string, unknown>;
  pendingCommandId: string | null;
  pendingBodySignature: string | null;
  pendingAnswer: Record<string, unknown> | null;
  submitting: boolean;
  error: string | null;
  errorCode: ApiErrorCode | null;
  outcomeUncertain: boolean;
  resolved: boolean;
}

function makeSessionKey(nodeId: string, sessionId: string): string {
  return `${nodeId}\u0000${sessionId}`;
}

function makeDialogKey(
  nodeId: string,
  sessionId: string,
  requestId: string,
): string {
  return `${nodeId}\u0000${sessionId}\u0000${requestId}`;
}

export function defaultSessionDraft(): SessionDraft {
  return {
    text: "",
    uploads: [],
    pendingSubmission: null,
    submitting: false,
    error: null,
    errorCode: null,
    outcomeUncertain: false,
    ownerUncertain: false,
    notSent: false,
    restartRequired: false,
    stopEpoch: 0,
  };
}

function defaultDialogDraft(): DialogDraft {
  return {
    answer: {},
    pendingCommandId: null,
    pendingBodySignature: null,
    pendingAnswer: null,
    submitting: false,
    error: null,
    errorCode: null,
    outcomeUncertain: false,
    resolved: false,
  };
}

function cloneRecord(value: Record<string, unknown>): Record<string, unknown> {
  try {
    return JSON.parse(JSON.stringify(value)) as Record<string, unknown>;
  } catch {
    return { ...value };
  }
}

/**
 * Manages idempotent composer drafts (preserving an immutable `pendingSubmission`
 * across retries on `502 peer_outcome_uncertain` and network failures) and strictly
 * addressed per-`(nodeId, sessionId, requestId)` dialog drafts.
 */
export class ComposerStore {
  sessionDrafts = $state<Record<string, SessionDraft>>({});
  dialogDrafts = $state<Record<string, DialogDraft>>({});
  readonly sessionParams = new SessionParamController();

  private readonly api: ZavodApi;
  private readonly generateId: () => string;
  private readonly sessionGenerations: Record<string, number> = Object.create(null);
  private requestSeq = 0;

  constructor(api: ZavodApi, generateId: () => string = uuidv7) {
    this.api = api;
    this.generateId = generateId;
  }

  private getSessionGeneration(key: string): number {
    return this.sessionGenerations[key] ?? 0;
  }

  private bumpSessionGeneration(key: string): void {
    this.sessionGenerations[key] = this.getSessionGeneration(key) + 1;
  }

  getDraft(nodeId: string, sessionId: string): SessionDraft {
    const key = makeSessionKey(nodeId, sessionId);
    return this.sessionDrafts[key] ?? defaultSessionDraft();
  }

  setDraftText(nodeId: string, sessionId: string, text: string): void {
    const key = makeSessionKey(nodeId, sessionId);
    const current = this.sessionDrafts[key] ?? defaultSessionDraft();
    this.sessionDrafts[key] = {
      ...current,
      text,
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
    const key = makeSessionKey(nodeId, sessionId);
    const current = this.sessionDrafts[key];
    if (!current) return;
    this.sessionDrafts[key] = {
      ...current,
      stopEpoch: current.stopEpoch + 1,
    };
  }

  removeUpload(nodeId: string, sessionId: string, localId: string): void {
    const key = makeSessionKey(nodeId, sessionId);
    const current = this.sessionDrafts[key];
    if (!current) return;
    const target = current.uploads.find(
      (u) => u.localId === localId || u.ref?.id === localId,
    );
    if (!target || target.status === "uploading" || target.reconciling) return;
    const uploads = current.uploads.filter(
      (u) => u.localId !== localId && u.ref?.id !== localId,
    );
    this.sessionDrafts[key] = {
      ...current,
      uploads,
    };
  }

  clearSessions(nodeId: string, removedIds: readonly string[]): void {
    if (removedIds.length === 0) return;
    this.sessionParams.clearSessions(nodeId, removedIds);
    let draftsChanged = false;
    const nextDrafts = { ...this.sessionDrafts };
    let dialogsChanged = false;
    const nextDialogs = { ...this.dialogDrafts };
    for (const sessionId of removedIds) {
      const key = makeSessionKey(nodeId, sessionId);
      this.bumpSessionGeneration(key);
      if (key in nextDrafts) {
        delete nextDrafts[key];
        draftsChanged = true;
      }
      const dialogPrefix = `${key}\u0000`;
      for (const dialogKey of Object.keys(nextDialogs)) {
        if (dialogKey.startsWith(dialogPrefix)) {
          delete nextDialogs[dialogKey];
          dialogsChanged = true;
        }
      }
    }
    if (draftsChanged) {
      this.sessionDrafts = nextDrafts;
    }
    if (dialogsChanged) {
      this.dialogDrafts = nextDialogs;
    }
  }

  discardPendingSubmission(nodeId: string, sessionId: string): void {
    const key = makeSessionKey(nodeId, sessionId);
    const current = this.sessionDrafts[key];
    if (!current || current.submitting) return;
    this.sessionDrafts[key] = {
      ...current,
      pendingSubmission: null,
      error: null,
      errorCode: null,
      outcomeUncertain: false,
      ownerUncertain: false,
      notSent: false,
      restartRequired: false,
    };
  }

  async uploadFiles(
    nodeId: string,
    sessionId: string,
    files: readonly File[],
    options: { readonly supportsDedup: boolean },
  ): Promise<void> {
    if (files.length === 0) return;
    const key = makeSessionKey(nodeId, sessionId);
    const gen = this.getSessionGeneration(key);
    const created = files.map((file) =>
      createUploadingItem(this.generateId(), file, options.supportsDedup),
    );
    const current = this.sessionDrafts[key] ?? defaultSessionDraft();
    this.sessionDrafts[key] = {
      ...current,
      uploads: [...current.uploads, ...created],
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
    const key = makeSessionKey(nodeId, sessionId);
    const gen = this.getSessionGeneration(key);
    const item = this.findUpload(key, localId);
    if (!item || !item.supportsDedup || !nodeSupportsDedup || item.status !== "uncertain" || item.reconciling) {
      return;
    }
    this.patchUpload(key, localId, (u) => ({
      ...u,
      reconciling: true,
      error: null,
    }));
    const res = await executeSessionUploadReconcile(this.api, nodeId, sessionId, localId);
    if (this.getSessionGeneration(key) !== gen) return;
    this.patchUpload(key, localId, (u) => {
      if (res.kind === "accepted") {
        return {
          ...u,
          status: "accepted",
          ref: res.ref,
          error: null,
          reconciling: false,
        };
      }
      return {
        ...u,
        status: res.kind,
        error: res.error,
        reconciling: false,
      };
    });
  }

  async retryUpload(
    nodeId: string,
    sessionId: string,
    localId: string,
    nodeSupportsDedup: boolean,
  ): Promise<void> {
    const key = makeSessionKey(nodeId, sessionId);
    const gen = this.getSessionGeneration(key);
    const item = this.findUpload(key, localId);
    if (!item || !item.file || item.status === "uploading" || item.status === "accepted" || item.reconciling) {
      return;
    }
    if (item.status === "legacy_uncertain" || item.status === "integrity_conflict") {
      return;
    }
    const usePut = item.supportsDedup && nodeSupportsDedup;
    // Never retry an uncertain upload without idempotent PUT support on the target node.
    if (item.status === "uncertain" && !usePut) {
      return;
    }
    const prevStatus = item.status;
    this.patchUpload(key, localId, (u) => ({
      ...u,
      status: "uploading",
      error: null,
    }));
    await this.runSingleUpload(key, gen, nodeId, sessionId, localId, usePut, prevStatus);
  }

  async reuploadAsNew(
    nodeId: string,
    sessionId: string,
    localId: string,
    nodeSupportsDedup: boolean,
  ): Promise<void> {
    const key = makeSessionKey(nodeId, sessionId);
    const item = this.findUpload(key, localId);
    if (!item || !item.file || item.status === "uploading" || item.reconciling) return;
    const file = item.file;
    this.removeUpload(nodeId, sessionId, localId);
    await this.uploadFiles(nodeId, sessionId, [file], { supportsDedup: nodeSupportsDedup });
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

  async submitInput(
    nodeId: string,
    sessionId: string,
    mode: InputMode = "send",
    options?: { readonly expectedTurnId?: string },
  ): Promise<ValidatedSubmitInputResponse | null> {
    const key = makeSessionKey(nodeId, sessionId);
    const current = this.sessionDrafts[key] ?? defaultSessionDraft();
    if (current.submitting || hasIncompleteSessionUploads(current.uploads)) {
      return null;
    }

    const expectedTurnId =
      mode === "steer" ? options?.expectedTurnId?.trim() || undefined : undefined;
    if (mode === "steer" && !expectedTurnId) {
      return null;
    }

    const text = current.text;
    const attachments = getAcceptedAttachments(current.uploads).map((att) => ({ ...att }));

    if (!text.trim() && attachments.length === 0) {
      return null;
    }

    const pending = current.pendingSubmission;
    if (pending && current.ownerUncertain) {
      return null;
    }
    if (
      pending &&
      matchesPendingSubmission(pending, mode, text, attachments, expectedTurnId)
    ) {
      return this.retryInput(nodeId, sessionId);
    }
    if (pending && current.outcomeUncertain) {
      return null;
    }

    const submission = freezePendingSubmission({
      commandId: this.generateId(),
      nodeId,
      sessionId,
      mode,
      expectedTurnId,
      text,
      attachments,
      fromDraft: true,
      requestSeq: ++this.requestSeq,
    });
    return this.sendInput(nodeId, sessionId, submission);
  }

  /**
   * Sends exactly one visible "Продолжай" message via `/input` without touching
   * or overwriting whatever the user may type while waiting.
   */
  async submitContinue(
    nodeId: string,
    sessionId: string,
  ): Promise<ValidatedSubmitInputResponse | null> {
    const key = makeSessionKey(nodeId, sessionId);
    const current = this.sessionDrafts[key] ?? defaultSessionDraft();
    if (
      current.submitting ||
      current.outcomeUncertain ||
      hasIncompleteSessionUploads(current.uploads)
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
    return this.sendInput(nodeId, sessionId, submission);
  }

  async retryInput(
    nodeId: string,
    sessionId: string,
  ): Promise<ValidatedSubmitInputResponse | null> {
    const current = this.getDraft(nodeId, sessionId);
    if (!current.pendingSubmission || current.submitting || current.ownerUncertain) {
      return null;
    }

    return this.sendInput(
      current.pendingSubmission.nodeId,
      current.pendingSubmission.sessionId,
      current.pendingSubmission,
    );
  }

  private async sendInput(
    nodeId: string,
    sessionId: string,
    submission: PendingSubmission,
  ): Promise<ValidatedSubmitInputResponse | null> {
    const key = makeSessionKey(nodeId, sessionId);
    const gen = this.getSessionGeneration(key);
    const current = this.sessionDrafts[key] ?? defaultSessionDraft();
    const wasUncertain = current.outcomeUncertain;
    const stopEpochBefore = current.stopEpoch;
    this.sessionDrafts[key] = {
      ...current,
      pendingSubmission: submission,
      submitting: true,
      error: null,
      errorCode: null,
      ownerUncertain: false,
      notSent: false,
      restartRequired: false,
    };

    try {
      const res = await dispatchSessionSubmission(this.api, submission);

      if (this.getSessionGeneration(key) !== gen || !(key in this.sessionDrafts)) {
        return res;
      }
      const latest = this.sessionDrafts[key];
      const outcome = classifySubmissionResponse(res);

      if (outcome.kind === "not_sent") {
        this.sessionDrafts[key] = {
          ...latest,
          pendingSubmission: null,
          submitting: false,
          error: outcome.message,
          errorCode: null,
          outcomeUncertain: false,
          ownerUncertain: false,
          notSent: true,
        };
        return res;
      }

      if (outcome.kind === "owner_uncertain") {
        this.sessionDrafts[key] = {
          ...latest,
          pendingSubmission: submission,
          submitting: false,
          error: outcome.message,
          errorCode: null,
          outcomeUncertain: true,
          ownerUncertain: true,
          notSent: false,
        };
        return res;
      }

      const latestAttachments = getAcceptedAttachments(latest.uploads);
      const stopRequestedDuringSubmit = latest.stopEpoch !== stopEpochBefore;
      const shouldClearDraft =
        submission.fromDraft &&
        !stopRequestedDuringSubmit &&
        !hasIncompleteSessionUploads(latest.uploads) &&
        matchesSubmissionContent(submission, latest.text, latestAttachments);
      this.sessionDrafts[key] = {
        ...latest,
        text: shouldClearDraft ? "" : latest.text,
        uploads: shouldClearDraft ? [] : latest.uploads,
        pendingSubmission: null,
        submitting: false,
        error: null,
        errorCode: null,
        outcomeUncertain: false,
        ownerUncertain: false,
        notSent: false,
      };
      return res;
    } catch (err) {
      if (this.getSessionGeneration(key) !== gen || !(key in this.sessionDrafts)) {
        return null;
      }
      const parsed = normalizeSubmissionError(err);
      const outcomeUncertain = wasUncertain || parsed.isUncertain;
      this.sessionDrafts[key] = {
        ...this.sessionDrafts[key],
        pendingSubmission:
          outcomeUncertain || parsed.code === "node_offline" ? submission : null,
        submitting: false,
        error: parsed.message,
        errorCode: parsed.code,
        outcomeUncertain,
        ownerUncertain: false,
        notSent: false,
        restartRequired: Boolean(parsed.restartRequired),
      };
      return null;
    }
  }

  getDialogDraft(
    nodeId: string,
    sessionId: string,
    requestId: string,
  ): DialogDraft {
    const key = makeDialogKey(nodeId, sessionId, requestId);
    return this.dialogDrafts[key] ?? defaultDialogDraft();
  }

  setDialogAnswer(
    nodeId: string,
    sessionId: string,
    requestId: string,
    answer: Record<string, unknown>,
  ): void {
    const key = makeDialogKey(nodeId, sessionId, requestId);
    const current = this.dialogDrafts[key] ?? defaultDialogDraft();
    this.dialogDrafts[key] = {
      ...current,
      answer,
      error: current.outcomeUncertain ? current.error : null,
      errorCode: current.outcomeUncertain ? current.errorCode : null,
    };
  }

  async submitDialogAnswer(
    nodeId: string,
    sessionId: string,
    requestId: string,
    answerOverride?: Record<string, unknown>,
  ): Promise<Schemas["RespondDialogResponse"] | null> {
    const sessionKey = makeSessionKey(nodeId, sessionId);
    const gen = this.getSessionGeneration(sessionKey);
    const key = makeDialogKey(nodeId, sessionId, requestId);
    const current = this.dialogDrafts[key] ?? defaultDialogDraft();
    if (current.submitting) {
      return null;
    }

    const answer = cloneRecord(answerOverride ?? current.answer);
    const signature = JSON.stringify(answer);
    const commandId =
      current.pendingCommandId && current.pendingBodySignature === signature
        ? current.pendingCommandId
        : this.generateId();

    this.dialogDrafts[key] = {
      ...current,
      answer,
      pendingCommandId: commandId,
      pendingBodySignature: signature,
      pendingAnswer: answer,
      submitting: true,
      error: null,
      errorCode: null,
    };

    try {
      const res = await this.api.respondDialog(
        nodeId,
        sessionId,
        requestId,
        commandId,
        answer,
      );
      if (this.getSessionGeneration(sessionKey) !== gen) return res;
      this.dialogDrafts[key] = {
        ...this.dialogDrafts[key],
        pendingCommandId: null,
        pendingBodySignature: null,
        pendingAnswer: null,
        submitting: false,
        error: null,
        errorCode: null,
        outcomeUncertain: false,
        resolved: true,
      };
      return res;
    } catch (err) {
      if (this.getSessionGeneration(sessionKey) !== gen) return null;
      const parsed = normalizeSubmissionError(err);
      const latest = this.dialogDrafts[key] ?? current;
      this.dialogDrafts[key] = {
        ...latest,
        pendingCommandId: commandId,
        pendingBodySignature: signature,
        pendingAnswer: answer,
        submitting: false,
        error: parsed.message,
        errorCode: parsed.code,
        outcomeUncertain: parsed.isUncertain,
      };
      return null;
    }
  }

  async retryDialogAnswer(
    nodeId: string,
    sessionId: string,
    requestId: string,
  ): Promise<Schemas["RespondDialogResponse"] | null> {
    const sessionKey = makeSessionKey(nodeId, sessionId);
    const gen = this.getSessionGeneration(sessionKey);
    const key = makeDialogKey(nodeId, sessionId, requestId);
    const current = this.dialogDrafts[key] ?? defaultDialogDraft();
    if (!current.pendingCommandId || !current.pendingAnswer || current.submitting) {
      return null;
    }

    const commandId = current.pendingCommandId;
    const pendingAnswer = cloneRecord(current.pendingAnswer);
    const signature = current.pendingBodySignature ?? JSON.stringify(pendingAnswer);
    const wasUncertain = current.outcomeUncertain;

    this.dialogDrafts[key] = {
      ...current,
      submitting: true,
      error: null,
      errorCode: null,
    };

    try {
      const res = await this.api.respondDialog(
        nodeId,
        sessionId,
        requestId,
        commandId,
        pendingAnswer,
      );
      if (this.getSessionGeneration(sessionKey) !== gen) return res;
      this.dialogDrafts[key] = {
        ...this.dialogDrafts[key],
        pendingCommandId: null,
        pendingBodySignature: null,
        pendingAnswer: null,
        submitting: false,
        error: null,
        errorCode: null,
        outcomeUncertain: false,
        resolved: true,
      };
      return res;
    } catch (err) {
      if (this.getSessionGeneration(sessionKey) !== gen) return null;
      const parsed = normalizeSubmissionError(err);
      const latest = this.dialogDrafts[key] ?? current;
      this.dialogDrafts[key] = {
        ...latest,
        pendingCommandId: commandId,
        pendingBodySignature: signature,
        pendingAnswer,
        submitting: false,
        error: parsed.message,
        errorCode: parsed.code,
        outcomeUncertain: wasUncertain || parsed.isUncertain,
      };
      return null;
    }
  }
}
