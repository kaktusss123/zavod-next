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

interface PendingCreation {
  readonly nodeId: string;
  readonly commandId: string;
  readonly request: Schemas["CreateSessionRequest"];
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

  private pendingCreation = $state.raw<PendingCreation | null>(null);
  creating = $state(false);
  creationUncertain = $state(false);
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
    if (!current || current.submitting) return;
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

    const pending = current.pendingSubmission;
    if (pending && matchesPendingSubmission(pending, mode, text, attachments)) {
      return this.retryInput(nodeId, sessionId);
    }
    if (pending && current.outcomeUncertain) {
      return null;
    }

    const submission = freezePendingSubmission(this.generateId(), mode, text, attachments);
    this.sessionDrafts[key] = { ...current, mode };
    return this.sendInput(nodeId, sessionId, submission);
  }

  async retryInput(
    nodeId: string,
    sessionId: string,
  ): Promise<Schemas["SubmitInputResponse"] | null> {
    const current = this.getDraft(nodeId, sessionId);
    if (!current.pendingSubmission || current.submitting) {
      return null;
    }

    return this.sendInput(nodeId, sessionId, current.pendingSubmission);
  }

  private async sendInput(
    nodeId: string,
    sessionId: string,
    submission: PendingSubmission,
  ): Promise<Schemas["SubmitInputResponse"] | null> {
    const key = makeSessionKey(nodeId, sessionId);
    const current = this.getDraft(nodeId, sessionId);
    const wasUncertain = current.outcomeUncertain;
    this.sessionDrafts[key] = {
      ...current,
      pendingSubmission: submission,
      submitting: true,
      error: null,
      errorCode: null,
    };

    try {
      const res = await this.api.submitInput(nodeId, sessionId, submission.commandId, {
        mode: submission.mode,
        text: submission.text,
        ...(submission.attachments.length > 0
          ? { attachments: submission.attachments.map((att) => ({ ...att })) }
          : {}),
      });

      const latest = this.getDraft(nodeId, sessionId);
      const draftUnchanged = matchesPendingSubmission(
        submission,
        latest.mode,
        latest.text,
        latest.attachments,
      );
      this.sessionDrafts[key] = {
        ...latest,
        mode: draftUnchanged ? "send" : latest.mode,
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
      const outcomeUncertain = wasUncertain || parsed.isUncertain;
      this.sessionDrafts[key] = {
        ...this.getDraft(nodeId, sessionId),
        pendingSubmission: outcomeUncertain || parsed.code === "node_offline" ? submission : null,
        submitting: false,
        error: parsed.message,
        errorCode: parsed.code,
        outcomeUncertain,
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

  get pendingCreationNodeId(): string | null {
    return this.pendingCreation?.nodeId ?? null;
  }

  createSession(nodeId: string, request: Schemas["CreateSessionRequest"]) {
    if (this.pendingCreation) return null;
    const projectPaths = request.projectPaths;
    this.pendingCreation = {
      nodeId,
      commandId: this.generateId(),
      request: { ...request, ...(projectPaths ? { projectPaths: [...projectPaths] } : {}) },
    };
    return this.retryCreateSession();
  }

  discardPendingCreation(): void {
    if (this.creating) return;
    this.pendingCreation = null;
    this.creationUncertain = false;
  }

  async retryCreateSession() {
    const attempt = this.pendingCreation;
    if (!attempt || this.creating) return null;
    const { nodeId, commandId, request } = attempt;
    this.creating = true;
    try {
      const result = await this.api.createSession(nodeId, commandId, request);
      this.pendingCreation = null;
      this.creationUncertain = false;
      return { nodeId, sessionId: result.session.id };
    } catch (err) {
      this.creationUncertain ||= normalizeError(err).isUncertain;
      if (!this.creationUncertain && !(err instanceof ApiError && err.isNodeOffline)) {
        this.pendingCreation = null;
      }
      throw err;
    } finally {
      this.creating = false;
    }
  }
}
