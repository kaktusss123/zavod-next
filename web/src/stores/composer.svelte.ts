import type { AttachmentRef, Schemas } from "../gen/client.js";
import { ApiError, type ApiErrorCode, type ZavodApi } from "../lib/api.js";
import { uuidv7 } from "../lib/uuidv7.js";

export type InputMode = Schemas["InputMode"];

export interface PendingSubmission {
  readonly commandId: string;
  readonly mode: InputMode;
  readonly text: string;
  readonly attachments: readonly AttachmentRef[];
}

export interface SessionDraft {
  text: string;
  mode: InputMode;
  attachments: AttachmentRef[];
  pendingSubmission: PendingSubmission | null;
  submitting: boolean;
  error: string | null;
  errorCode: ApiErrorCode | null;
  outcomeUncertain: boolean;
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

function defaultSessionDraft(): SessionDraft {
  return {
    text: "",
    mode: "send",
    attachments: [],
    pendingSubmission: null,
    submitting: false,
    error: null,
    errorCode: null,
    outcomeUncertain: false,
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

function buildInputSignature(
  mode: InputMode,
  text: string,
  attachments: readonly AttachmentRef[],
): string {
  return JSON.stringify({
    mode,
    text,
    attachments: attachments.map((a) => a.id),
  });
}

function freezePendingSubmission(
  commandId: string,
  mode: InputMode,
  text: string,
  attachments: readonly AttachmentRef[],
): PendingSubmission {
  const frozenAttachments = Object.freeze(
    attachments.map((att) => Object.freeze({ ...att })),
  );
  return Object.freeze({
    commandId,
    mode,
    text,
    attachments: frozenAttachments,
  });
}

function matchesPendingSubmission(
  pending: PendingSubmission,
  mode: InputMode,
  text: string,
  attachments: readonly AttachmentRef[],
): boolean {
  return (
    buildInputSignature(pending.mode, pending.text, pending.attachments) ===
    buildInputSignature(mode, text, attachments)
  );
}

function cloneRecord(value: Record<string, unknown>): Record<string, unknown> {
  try {
    return JSON.parse(JSON.stringify(value)) as Record<string, unknown>;
  } catch {
    return { ...value };
  }
}

function normalizeError(err: unknown): {
  message: string;
  code: ApiErrorCode;
  isUncertain: boolean;
} {
  if (err instanceof ApiError) {
    return {
      message: err.message,
      code: err.code,
      isUncertain: err.isUncertain,
    };
  }
  return {
    message: err instanceof Error ? err.message : "Unknown network error",
    code: "network_error",
    isUncertain: true,
  };
}

/**
 * Manages idempotent composer drafts (preserving an immutable `pendingSubmission`
 * across retries on `502 peer_outcome_uncertain` and network failures) and strictly
 * addressed per-`(nodeId, sessionId, requestId)` dialog drafts.
 */
export class ComposerStore {
  sessionDrafts = $state<Record<string, SessionDraft>>({});
  dialogDrafts = $state<Record<string, DialogDraft>>({});

  private createCommandIds: Record<string, string> = {};
  private readonly api: ZavodApi;
  private readonly generateId: () => string;

  constructor(api: ZavodApi, generateId: () => string = uuidv7) {
    this.api = api;
    this.generateId = generateId;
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
    };
  }

  setDraftMode(nodeId: string, sessionId: string, mode: InputMode): void {
    const key = makeSessionKey(nodeId, sessionId);
    const current = this.sessionDrafts[key] ?? defaultSessionDraft();
    this.sessionDrafts[key] = {
      ...current,
      mode,
    };
  }

  addAttachment(
    nodeId: string,
    sessionId: string,
    attachment: AttachmentRef,
  ): void {
    const key = makeSessionKey(nodeId, sessionId);
    const current = this.sessionDrafts[key] ?? defaultSessionDraft();
    this.sessionDrafts[key] = {
      ...current,
      attachments: [...current.attachments, attachment],
    };
  }

  removeAttachment(
    nodeId: string,
    sessionId: string,
    attachmentId: string,
  ): void {
    const key = makeSessionKey(nodeId, sessionId);
    const current = this.sessionDrafts[key] ?? defaultSessionDraft();
    this.sessionDrafts[key] = {
      ...current,
      attachments: current.attachments.filter((a) => a.id !== attachmentId),
    };
  }

  discardPendingSubmission(nodeId: string, sessionId: string): void {
    const key = makeSessionKey(nodeId, sessionId);
    const current = this.sessionDrafts[key];
    if (!current) return;
    this.sessionDrafts[key] = {
      ...current,
      pendingSubmission: null,
      error: null,
      errorCode: null,
      outcomeUncertain: false,
    };
  }

  async uploadAttachment(
    nodeId: string,
    sessionId: string,
    file: File,
  ): Promise<AttachmentRef> {
    const ref = await this.api.uploadSessionFile(nodeId, sessionId, file);
    this.addAttachment(nodeId, sessionId, ref);
    return ref;
  }

  async submitInput(
    nodeId: string,
    sessionId: string,
    overrideMode?: InputMode,
  ): Promise<Schemas["SubmitInputResponse"] | null> {
    const key = makeSessionKey(nodeId, sessionId);
    const current = this.sessionDrafts[key] ?? defaultSessionDraft();
    if (current.submitting) {
      return null;
    }

    const mode = overrideMode ?? current.mode;
    const text = current.text;
    const attachments = current.attachments.map((att) => ({ ...att }));

    if (!text.trim() && attachments.length === 0) {
      return null;
    }

    const existingPending = current.pendingSubmission;
    const existingUncertain = current.outcomeUncertain;
    const existingError = current.error;
    const existingErrorCode = current.errorCode;

    const isSameAsPending =
      existingPending !== null &&
      matchesPendingSubmission(existingPending, mode, text, attachments);

    // Reuse pendingSubmission.commandId ONLY when the draft is an exact match;
    // never mix a new edited draft with an older pendingSubmission's commandId.
    const commandId = isSameAsPending
      ? existingPending.commandId
      : this.generateId();

    const submission = isSameAsPending
      ? existingPending
      : freezePendingSubmission(commandId, mode, text, attachments);

    this.sessionDrafts[key] = {
      ...current,
      mode,
      submitting: true,
      error: isSameAsPending ? null : existingUncertain ? existingError : null,
      errorCode: isSameAsPending
        ? null
        : existingUncertain
          ? existingErrorCode
          : null,
    };

    const preserveOldUncertain =
      !isSameAsPending && existingPending !== null && existingUncertain;

    try {
      const res = await this.api.submitInput(nodeId, sessionId, commandId, {
        mode,
        text,
        ...(attachments.length > 0 ? { attachments } : {}),
      });

      this.sessionDrafts[key] = {
        ...defaultSessionDraft(),
        mode,
        pendingSubmission: preserveOldUncertain ? existingPending : null,
        error: preserveOldUncertain ? existingError : null,
        errorCode: preserveOldUncertain ? existingErrorCode : null,
        outcomeUncertain: preserveOldUncertain,
      };
      return res;
    } catch (err) {
      const parsed = normalizeError(err);
      const latest = this.sessionDrafts[key] ?? current;

      if (preserveOldUncertain) {
        this.sessionDrafts[key] = {
          ...latest,
          pendingSubmission: existingPending,
          submitting: false,
          error: parsed.message,
          errorCode: parsed.code,
          outcomeUncertain: true,
        };
        return null;
      }

      const shouldStorePending =
        parsed.isUncertain || parsed.code === "node_offline";

      this.sessionDrafts[key] = {
        ...latest,
        pendingSubmission: shouldStorePending
          ? submission
          : isSameAsPending
            ? existingPending
            : null,
        submitting: false,
        error: parsed.message,
        errorCode: parsed.code,
        outcomeUncertain: isSameAsPending
          ? existingUncertain || parsed.isUncertain
          : shouldStorePending
            ? parsed.isUncertain
            : false,
      };
      return null;
    }
  }

  /**
   * Retries the immutable `pendingSubmission` with its EXACT original `commandId`
   * and payload (`mode`, `text`, `attachments`), regardless of any edits made to
   * the composer draft after the failure. Never generates a new UUID.
   */
  async retryInput(
    nodeId: string,
    sessionId: string,
  ): Promise<Schemas["SubmitInputResponse"] | null> {
    const key = makeSessionKey(nodeId, sessionId);
    const current = this.sessionDrafts[key] ?? defaultSessionDraft();
    const pending = current.pendingSubmission;
    if (!pending || current.submitting) {
      return null;
    }

    const wasUncertain = current.outcomeUncertain;

    this.sessionDrafts[key] = {
      ...current,
      submitting: true,
      error: null,
      errorCode: null,
    };

    try {
      const res = await this.api.submitInput(
        nodeId,
        sessionId,
        pending.commandId,
        {
          mode: pending.mode,
          text: pending.text,
          ...(pending.attachments.length > 0
            ? { attachments: pending.attachments.map((att) => ({ ...att })) }
            : {}),
        },
      );

      const latest = this.sessionDrafts[key] ?? current;
      const draftUnchanged = matchesPendingSubmission(
        pending,
        latest.mode,
        latest.text,
        latest.attachments,
      );

      this.sessionDrafts[key] = {
        ...latest,
        text: draftUnchanged ? "" : latest.text,
        attachments: draftUnchanged ? [] : latest.attachments,
        pendingSubmission: null,
        submitting: false,
        error: null,
        errorCode: null,
        outcomeUncertain: false,
      };
      return res;
    } catch (err) {
      const parsed = normalizeError(err);
      const latest = this.sessionDrafts[key] ?? current;
      this.sessionDrafts[key] = {
        ...latest,
        pendingSubmission: pending,
        submitting: false,
        error: parsed.message,
        errorCode: parsed.code,
        outcomeUncertain: wasUncertain || parsed.isUncertain,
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
      const parsed = normalizeError(err);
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
      const parsed = normalizeError(err);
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

  async createSession(
    nodeId: string,
    request: Schemas["CreateSessionRequest"],
  ): Promise<Schemas["CreateSessionResponse"]> {
    const signature = JSON.stringify({ nodeId, request });
    const existing = this.createCommandIds[signature];
    const commandId = existing ?? this.generateId();
    this.createCommandIds[signature] = commandId;

    try {
      const res = await this.api.createSession(nodeId, commandId, request);
      delete this.createCommandIds[signature];
      return res;
    } catch (err) {
      if (err instanceof ApiError && !err.isUncertain && !err.isNodeOffline) {
        delete this.createCommandIds[signature];
      }
      throw err;
    }
  }
}
