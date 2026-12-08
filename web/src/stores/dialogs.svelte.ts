import type { Dialog, Schemas, StreamEvent } from "../gen/client.js";
import type { ZavodApi } from "../lib/api.js";
import {
  indexDialogEvents,
  type DialogState,
} from "../lib/dialogAnswers.js";
import {
  deleteEntriesByPrefix,
  DialogDraftState,
  hasKeyWithPrefix,
  omitRecordKey,
  type ClarificationDraft,
  type SessionDialogUiState,
} from "../lib/dialogDraftState.svelte.js";
import {
  buildRecoveredDialogMessage,
  isDialogOperationInFlightOrSettled,
  makeDialogKey,
  reconcileDialogWithServer,
  reconcileMissingDialog,
  resolveHttpErrorTransition,
  resolveHttpReceiptTransition,
  type DialogEditDraft,
  type DialogOperation,
  type DialogTransition,
  type FrozenDialogAttempt,
} from "../lib/dialogReconciliation.js";
import type {
  UserInputDraftValue,
  UserInputQuestion,
} from "../lib/dialogs.js";
import type { KeyValueStorage } from "../lib/firstSendRecoveryStorage.js";
import { SessionCommandRecoveryLedger } from "../lib/sessionCommandRecoveryLedger.svelte.js";
import type { SessionCommandRecoveryStatus } from "../lib/sessionCommandRecoveryStorage.js";
import { sessionAddressKey } from "../lib/sessionList.js";
import type {
  ClarificationResult,
  PendingSubmission,
} from "../lib/sessionSubmission.js";
import { uuidv7 } from "../lib/uuidv7.js";

export {
  isDialogOperationInFlightOrSettled,
  makeDialogKey,
  type ClarificationDraft,
  type ClarificationResult,
  type DialogEditDraft,
  type DialogOperation,
  type FrozenDialogAttempt,
};

export interface DialogSubmitOptions {
  readonly streamId?: string;
  readonly summaryText?: string;
  readonly isSecret?: boolean;
  readonly exactAnswerJson?: string;
}

function cloneRecord(
  value: Readonly<Record<string, unknown>>,
): Record<string, unknown> {
  try {
    return JSON.parse(JSON.stringify(value)) as Record<string, unknown>;
  } catch {
    return { ...value };
  }
}

function extractOperationCommandId(
  op: DialogOperation | null | undefined,
): string | null {
  if (!op) return null;
  if ("attempt" in op) return op.attempt.commandId;
  if (op.kind === "recovered_uncertain") return op.commandId;
  return null;
}

/**
 * Single in-memory owner of dialog editable drafts, active/unsettled dialog
 * operations, clarification drafts, and reconciliation with server state.
 * Resolved dialogs are evicted rather than retained forever. Only opaque
 * command recovery keys are persisted via the shared tab recovery ledger;
 * dialog answers and secrets are never written to browser storage.
 */
export class DialogStore {
  operations = $state<Record<string, DialogOperation>>({});
  readonly ledger: SessionCommandRecoveryLedger | null;

  private readonly drafts = new DialogDraftState();
  private readonly ownsLedger: boolean;
  private readonly api: ZavodApi;
  private readonly generateId: () => string;
  private readonly sessionGenerations: Record<string, number> = Object.create(null);
  private readonly lastKnownServerState: Record<string, DialogState> =
    Object.create(null);

  constructor(
    api: ZavodApi,
    generateId: () => string = uuidv7,
    options?: {
      readonly ledger?: SessionCommandRecoveryLedger;
      readonly storage?: KeyValueStorage | null;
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
    this.hydrateFromLedger();
  }

  get edits(): Record<string, DialogEditDraft> {
    return this.drafts.edits;
  }

  get clarifications(): Record<string, ClarificationDraft> {
    return this.drafts.clarifications;
  }

  get dismissedNotices(): Record<string, true> {
    return this.drafts.dismissedNotices;
  }

  get sessionUi(): Record<string, SessionDialogUiState> {
    return this.drafts.sessionUi;
  }

  getEdit(nodeId: string, sessionId: string, requestId: string): DialogEditDraft {
    return this.drafts.getEdit(makeDialogKey(nodeId, sessionId, requestId));
  }

  getOperation(
    nodeId: string,
    sessionId: string,
    requestId: string,
  ): DialogOperation | null {
    return this.operations[makeDialogKey(nodeId, sessionId, requestId)] ?? null;
  }

  /**
   * Lists addressed dialog operations currently tracked for `(nodeId, sessionId)`.
   */
  getSessionOperations(
    nodeId: string,
    sessionId: string,
  ): readonly { readonly requestId: string; readonly operation: DialogOperation }[] {
    const prefix = makeDialogKey(nodeId, sessionId, "");
    const out: Array<{ readonly requestId: string; readonly operation: DialogOperation }> =
      [];
    for (const [key, operation] of Object.entries(this.operations)) {
      if (key.startsWith(prefix)) {
        out.push({ requestId: key.slice(prefix.length), operation });
      }
    }
    return out;
  }

  hasVisibleOperations(nodeId: string, sessionId: string): boolean {
    const prefix = makeDialogKey(nodeId, sessionId, "");
    for (const [key, op] of Object.entries(this.operations)) {
      if (!key.startsWith(prefix)) continue;
      if (op.kind === "recovered_uncertain" || op.kind === "network_uncertain") {
        return true;
      }
      if (
        (op.kind === "owner_uncertain" || op.kind === "closed") &&
        !this.drafts.isNoticeDismissed(key)
      ) {
        return true;
      }
    }
    return false;
  }

  /**
   * Removes temporary post-reload protection for an addressed dialog operation
   * after reconciliation or explicit user dismissal with duplicate-risk notice.
   */
  dismissRecoveredOperation(
    nodeId: string,
    sessionId: string,
    requestId: string,
  ): void {
    const key = makeDialogKey(nodeId, sessionId, requestId);
    const op = this.operations[key];
    if (!op || op.kind !== "recovered_uncertain") return;
    this.ledger?.remove(op.commandId);
    this.setOperation(key, null);
  }

  getClarification(
    nodeId: string,
    sessionId: string,
    requestId: string,
  ): ClarificationDraft {
    return this.drafts.getClarification(makeDialogKey(nodeId, sessionId, requestId));
  }

  isNoticeDismissed(nodeId: string, sessionId: string, requestId: string): boolean {
    return this.drafts.isNoticeDismissed(makeDialogKey(nodeId, sessionId, requestId));
  }

  dismissNotice(nodeId: string, sessionId: string, requestId: string): void {
    this.drafts.dismissNotice(makeDialogKey(nodeId, sessionId, requestId));
  }

  setRawDraft(
    nodeId: string,
    sessionId: string,
    requestId: string,
    rawText: string,
    isSecret = false,
  ): void {
    if (isSecret) return;
    const key = makeDialogKey(nodeId, sessionId, requestId);
    this.drafts.patchEdit(key, { rawText });
    this.clearFailedOperation(key);
  }

  setRawMode(
    nodeId: string,
    sessionId: string,
    requestId: string,
    rawMode: boolean,
    isSecret = false,
  ): void {
    if (isSecret) return;
    const key = makeDialogKey(nodeId, sessionId, requestId);
    this.drafts.patchEdit(key, { rawMode });
  }

  setUserInputDraft(
    nodeId: string,
    sessionId: string,
    requestId: string,
    questions: readonly UserInputQuestion[],
    questionId: string,
    patch: Partial<UserInputDraftValue>,
  ): void {
    const key = makeDialogKey(nodeId, sessionId, requestId);
    if (this.drafts.setUserInputDraft(key, questions, questionId, patch)) {
      this.clearFailedOperation(key);
    }
  }

  setClarificationOpen(
    nodeId: string,
    sessionId: string,
    requestId: string,
    open: boolean,
  ): void {
    this.drafts.setClarificationOpen(makeDialogKey(nodeId, sessionId, requestId), open);
  }

  setClarificationText(
    nodeId: string,
    sessionId: string,
    requestId: string,
    text: string,
  ): void {
    this.drafts.setClarificationText(makeDialogKey(nodeId, sessionId, requestId), text);
  }

  unlockClarificationResend(
    nodeId: string,
    sessionId: string,
    requestId: string,
  ): void {
    this.drafts.unlockClarificationResend(
      makeDialogKey(nodeId, sessionId, requestId),
    );
  }

  recordClarificationResult(
    submission: PendingSubmission,
    result: ClarificationResult,
  ): void {
    if (!submission.dialogRequestId) return;
    const key = makeDialogKey(
      submission.nodeId,
      submission.sessionId,
      submission.dialogRequestId,
    );
    this.drafts.recordClarificationResult(key, submission, result);
  }

  isDeferred(nodeId: string, sessionId: string): boolean {
    return this.drafts.isDeferred(sessionAddressKey(nodeId, sessionId));
  }

  setDeferred(nodeId: string, sessionId: string, deferred: boolean): void {
    this.drafts.setDeferred(sessionAddressKey(nodeId, sessionId), deferred);
  }

  getActiveQuestionId(nodeId: string, sessionId: string): string | null {
    return this.drafts.getActiveQuestionId(sessionAddressKey(nodeId, sessionId));
  }

  getOpenedPermissionId(nodeId: string, sessionId: string): string | null {
    return this.drafts.getOpenedPermissionId(sessionAddressKey(nodeId, sessionId));
  }

  openPermission(nodeId: string, sessionId: string, requestId: string): void {
    this.drafts.openPermission(sessionAddressKey(nodeId, sessionId), requestId);
  }

  collapsePermission(
    nodeId: string,
    sessionId: string,
    force = false,
  ): void {
    this.drafts.collapsePermission(sessionAddressKey(nodeId, sessionId), force);
  }

  selectQuestion(
    nodeId: string,
    sessionId: string,
    requestId: string | null,
  ): void {
    this.drafts.selectQuestion(sessionAddressKey(nodeId, sessionId), requestId);
  }

  async submitDialogAnswer(
    nodeId: string,
    sessionId: string,
    requestId: string,
    answer: Readonly<Record<string, unknown>>,
    options?: DialogSubmitOptions,
  ): Promise<Schemas["RespondDialogResponse"] | null> {
    const key = makeDialogKey(nodeId, sessionId, requestId);
    if (isDialogOperationInFlightOrSettled(this.operations[key])) {
      return null;
    }

    const frozenAnswer = Object.freeze(cloneRecord(answer));
    const isSecret = Boolean(options?.isSecret);
    const rawSummary = options?.summaryText;
    const summaryText =
      isSecret || !rawSummary || rawSummary.trim().length === 0
        ? null
        : rawSummary;
    const exactAnswerJson =
      typeof options?.exactAnswerJson === "string" &&
      options.exactAnswerJson.length > 0
        ? options.exactAnswerJson
        : undefined;
    const attempt: FrozenDialogAttempt = Object.freeze({
      commandId: this.generateId(),
      nodeId,
      sessionId,
      requestId,
      streamId: options?.streamId ?? null,
      answer: frozenAnswer,
      ...(exactAnswerJson !== undefined ? { exactAnswerJson } : {}),
      summaryText,
      isSecret,
    });

    return this.beginRespondAttempt(key, attempt, false);
  }

  async retryDialogAnswer(
    nodeId: string,
    sessionId: string,
    requestId: string,
  ): Promise<Schemas["RespondDialogResponse"] | null> {
    const key = makeDialogKey(nodeId, sessionId, requestId);
    const current = this.operations[key];
    if (current?.kind !== "network_uncertain") {
      return null;
    }
    return this.beginRespondAttempt(key, current.attempt, true);
  }

  /**
   * Reconciles in-memory dialog operations and drafts with authoritative server
   * dialogs and stream events for a specific (nodeId, sessionId).
   */
  reconcileWithSession(
    nodeId: string,
    sessionId: string,
    dialogs: readonly Dialog[],
    events: readonly StreamEvent[],
    isFreshSnapshot = false,
    hasAuthoritativeSnapshot = true,
  ): void {
    const prefix = makeDialogKey(nodeId, sessionId, "");
    const sessionKey = sessionAddressKey(nodeId, sessionId);
    const hasTrackedState =
      hasKeyWithPrefix(this.operations, prefix) ||
      hasKeyWithPrefix(this.drafts.edits, prefix) ||
      hasKeyWithPrefix(this.lastKnownServerState, prefix) ||
      Object.hasOwn(this.drafts.sessionUi, sessionKey) ||
      Object.hasOwn(this.drafts.permissionUi, sessionKey);
    if (dialogs.length === 0 && !hasTrackedState && !isFreshSnapshot) return;

    const eventIndex =
      events.length > 0 ? indexDialogEvents(events, sessionId) : null;
    const presentKeys: Record<string, true> = Object.create(null);

    for (const dialog of dialogs) {
      if (dialog.sessionId !== sessionId) continue;
      const key = makeDialogKey(nodeId, sessionId, dialog.requestId);
      presentKeys[key] = true;
      this.lastKnownServerState[key] = dialog.state;

      const transition = reconcileDialogWithServer(
        dialog,
        this.operations[key],
        this.drafts.edits[key],
        eventIndex?.[dialog.requestId],
        isFreshSnapshot,
      );
      this.applyTransition(key, transition, { fromServer: true });
    }

    if (isFreshSnapshot) {
      for (const key of Object.keys(this.lastKnownServerState)) {
        if (key.startsWith(prefix) && !presentKeys[key]) {
          delete this.lastKnownServerState[key];
        }
      }
      for (const key of Object.keys(this.operations)) {
        if (!key.startsWith(prefix) || presentKeys[key]) continue;
        const op = this.operations[key];
        if (op) {
          this.applyTransition(
            key,
            reconcileMissingDialog(
              op,
              true,
              this.drafts.edits[key],
            ),
            {
              fromServer: true,
            },
          );
        }
      }
    }

    this.drafts.reconcileSessionUi(nodeId, sessionId, dialogs, this.operations);
    this.drafts.reconcilePermissionUi(
      nodeId,
      sessionId,
      dialogs,
      this.operations,
      hasAuthoritativeSnapshot,
    );
  }

  clearSessions(nodeId: string, removedIds: readonly string[]): void {
    if (removedIds.length === 0) return;
    if (this.ownsLedger) {
      this.ledger?.clearSessions(nodeId, removedIds);
    }
    const prefixes: string[] = [];
    const sessionKeys: string[] = [];

    for (const sessionId of removedIds) {
      const sessionKey = sessionAddressKey(nodeId, sessionId);
      this.sessionGenerations[sessionKey] =
        (this.sessionGenerations[sessionKey] ?? 0) + 1;
      sessionKeys.push(sessionKey);
      prefixes.push(makeDialogKey(nodeId, sessionId, ""));
    }

    for (const key of Object.keys(this.lastKnownServerState)) {
      if (prefixes.some((p) => key.startsWith(p))) {
        delete this.lastKnownServerState[key];
      }
    }

    const opsRes = deleteEntriesByPrefix(this.operations, prefixes);
    if (opsRes.changed) this.operations = opsRes.next;
    this.drafts.clearSessions(sessionKeys, prefixes);
  }

  private clearFailedOperation(key: string): void {
    if (this.operations[key]?.kind === "failed") {
      this.setOperation(key, null);
    }
  }

  private setOperation(key: string, op: DialogOperation | null): void {
    if (op === null) {
      const next = omitRecordKey(this.operations, key);
      if (next) this.operations = next;
      return;
    }
    this.operations = { ...this.operations, [key]: op };
  }

  private hydrateFromLedger(): void {
    if (!this.ledger) return;
    const nextOps: Record<string, DialogOperation> = {};
    for (const rec of this.ledger.getByKind("dialog_respond")) {
      const key = makeDialogKey(rec.nodeId, rec.sessionId, rec.requestId);
      nextOps[key] = {
        kind: "recovered_uncertain",
        commandId: rec.commandId,
        nodeId: rec.nodeId,
        sessionId: rec.sessionId,
        requestId: rec.requestId,
        ...(rec.deliveryAttemptId
          ? { deliveryAttemptId: rec.deliveryAttemptId }
          : {}),
        persistedStatus: rec.status,
        message: buildRecoveredDialogMessage(rec.status),
      };
    }
    if (Object.keys(nextOps).length > 0) {
      this.operations = nextOps;
    }
  }

  private persistAttempt(
    attempt: Pick<
      FrozenDialogAttempt,
      "nodeId" | "sessionId" | "requestId" | "commandId"
    >,
    status: SessionCommandRecoveryStatus,
    deliveryAttemptId?: string,
  ): void {
    this.ledger?.upsert({
      version: 1,
      kind: "dialog_respond",
      nodeId: attempt.nodeId,
      sessionId: attempt.sessionId,
      requestId: attempt.requestId,
      commandId: attempt.commandId,
      status,
      ...(deliveryAttemptId ? { deliveryAttemptId } : {}),
    });
  }

  private applyTransition(
    key: string,
    transition: DialogTransition,
    opts?: { readonly fromServer?: boolean; readonly deliveryAttemptId?: string },
  ): void {
    const prevOp = this.operations[key];
    const prevCommandId = extractOperationCommandId(prevOp);

    if (transition.operation !== undefined) {
      this.setOperation(key, transition.operation);
      const nextOp = transition.operation;
      if (
        nextOp === null ||
        nextOp.kind === "failed" ||
        nextOp.kind === "closed"
      ) {
        if (prevCommandId) this.ledger?.remove(prevCommandId);
      } else if (nextOp.kind === "owner_uncertain") {
        if (opts?.fromServer) {
          if (prevCommandId) this.ledger?.remove(prevCommandId);
        } else if (prevOp && "attempt" in prevOp) {
          this.persistAttempt(
            prevOp.attempt,
            "owner_uncertain",
            opts?.deliveryAttemptId,
          );
        }
      } else if (nextOp.kind === "accepted" || nextOp.kind === "dispatching") {
        this.persistAttempt(
          nextOp.attempt,
          "awaiting_sync",
          opts?.deliveryAttemptId,
        );
      } else if (nextOp.kind === "network_uncertain") {
        this.persistAttempt(nextOp.attempt, "uncertain");
      }
    }
    if (transition.clearEdit) {
      this.drafts.clearEdit(key);
    }
    if (transition.seedClarification) {
      this.drafts.seedClarificationText(key, transition.seedClarification);
    }
  }

  private async beginRespondAttempt(
    key: string,
    attempt: FrozenDialogAttempt,
    wasUncertain: boolean,
  ): Promise<Schemas["RespondDialogResponse"] | null> {
    const sessionKey = sessionAddressKey(attempt.nodeId, attempt.sessionId);
    const gen = this.sessionGenerations[sessionKey] ?? 0;

    this.drafts.clearDismissed(key);
    // Persist minimal recovery address and key BEFORE sending the HTTP request.
    this.persistAttempt(attempt, "pending");
    this.setOperation(key, { kind: "submitting", attempt, wasUncertain });

    const isStillActiveAttempt = (): boolean => {
      if ((this.sessionGenerations[sessionKey] ?? 0) !== gen) return false;
      const op = this.operations[key];
      return op?.kind === "submitting" && op.attempt.commandId === attempt.commandId;
    };

    try {
      const exactValue: [string?] =
        attempt.exactAnswerJson === undefined ? [] : [attempt.exactAnswerJson];
      const res = await this.api.respondDialog(
        attempt.nodeId,
        attempt.sessionId,
        attempt.requestId,
        attempt.commandId,
        cloneRecord(attempt.answer),
        ...exactValue,
      );
      if (!isStillActiveAttempt()) return res;
      const deliveryAttemptId =
        "deliveryAttemptId" in res && typeof res.deliveryAttemptId === "string"
          ? res.deliveryAttemptId
          : undefined;
      this.applyTransition(
        key,
        resolveHttpReceiptTransition(
          attempt,
          res,
          this.lastKnownServerState[key],
          this.drafts.edits[key],
        ),
        { deliveryAttemptId },
      );
      return res;
    } catch (err) {
      if (!isStillActiveAttempt()) return null;
      this.applyTransition(
        key,
        resolveHttpErrorTransition(
          attempt,
          err,
          wasUncertain,
          this.drafts.edits[key],
        ),
      );
      return null;
    }
  }
}
