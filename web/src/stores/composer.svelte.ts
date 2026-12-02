import type { AttachmentRef, Schemas } from "../gen/client.js";
import { ApiError, type ApiErrorCode, type ZavodApi } from "../lib/api.js";
import { uuidv7 } from "../lib/uuidv7.js";

export type InputMode = Schemas["InputMode"];

export interface SessionDraft {
  text: string;
  mode: InputMode;
  attachments: AttachmentRef[];
  pendingCommandId: string | null;
  pendingBodySignature: string | null;
  submitting: boolean;
  error: string | null;
  errorCode: ApiErrorCode | null;
  outcomeUncertain: boolean;
}

export interface DialogDraft {
  answer: Record<string, unknown>;
  pendingCommandId: string | null;
  pendingBodySignature: string | null;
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
    pendingCommandId: null,
    pendingBodySignature: null,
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
  attachments: AttachmentRef[],
): string {
  return JSON.stringify({
    mode,
    text,
    attachments: attachments.map((a) => a.id),
  });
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
 * Manages idempotent composer drafts (preserving `intakeCommandId` across retries
 * on `502 peer_outcome_uncertain` and network failures) and strictly addressed
 * per-`(nodeId, sessionId, requestId)` dialog drafts.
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
      error: current.outcomeUncertain ? current.error : null,
      errorCode: current.outcomeUncertain ? current.errorCode : null,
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

  discardPendingInput(nodeId: string, sessionId: string): void {
    const key = makeSessionKey(nodeId, sessionId);
    const current = this.sessionDrafts[key];
    if (!current) return;
    this.sessionDrafts[key] = {
      ...current,
      pendingCommandId: null,
      pendingBodySignature: null,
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
    const attachments = current.attachments;

    if (!text.trim() && attachments.length === 0) {
      return null;
    }

    const signature = buildInputSignature(mode, text, attachments);
    const commandId =
      current.pendingCommandId && current.pendingBodySignature === signature
        ? current.pendingCommandId
        : this.generateId();

    this.sessionDrafts[key] = {
      ...current,
      mode,
      pendingCommandId: commandId,
      pendingBodySignature: signature,
      submitting: true,
      error: null,
      errorCode: null,
    };

    try {
      const res = await this.api.submitInput(nodeId, sessionId, commandId, {
        mode,
        text,
        ...(attachments.length > 0 ? { attachments } : {}),
      });
      this.sessionDrafts[key] = {
        ...defaultSessionDraft(),
        mode,
      };
      return res;
    } catch (err) {
      const parsed = normalizeError(err);
      const latest = this.sessionDrafts[key] ?? current;
      this.sessionDrafts[key] = {
        ...latest,
        pendingCommandId: commandId,
        pendingBodySignature: signature,
        submitting: false,
        error: parsed.message,
        errorCode: parsed.code,
        outcomeUncertain: parsed.isUncertain,
      };
      return null;
    }
  }

  async retryInput(
    nodeId: string,
    sessionId: string,
  ): Promise<Schemas["SubmitInputResponse"] | null> {
    return this.submitInput(nodeId, sessionId);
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

    const answer = answerOverride ?? current.answer;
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
        submitting: false,
        error: parsed.message,
        errorCode: parsed.code,
        outcomeUncertain: parsed.isUncertain,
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
