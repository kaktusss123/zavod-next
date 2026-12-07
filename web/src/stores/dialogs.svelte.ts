import type { Dialog, Schemas, StreamEvent } from "../gen/client.js";
import type { ZavodApi } from "../lib/api.js";
import {
  indexDialogEvents,
  isAddressedQuestionDialog,
  type DialogState,
} from "../lib/dialogAnswers.js";
import {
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
import {
  buildUserInputAnswer,
  hasSecretUserInputQuestion,
  type UserInputDraftValue,
  type UserInputQuestion,
} from "../lib/dialogs.js";
import { sessionAddressKey } from "../lib/sessionList.js";
import { uuidv7 } from "../lib/uuidv7.js";

export {
  isDialogOperationInFlightOrSettled,
  makeDialogKey,
  type DialogEditDraft,
  type DialogOperation,
  type FrozenDialogAttempt,
};

export interface ClarificationDraft {
  readonly open: boolean;
  readonly text: string;
  readonly sentText: string | null;
}

export interface DialogSubmitOptions {
  readonly streamId?: string;
  readonly summaryText?: string;
  readonly isSecret?: boolean;
}

interface SessionDialogUiState {
  readonly deferred: boolean;
  readonly activeRequestId: string | null;
}

const EMPTY_EDIT: DialogEditDraft = Object.freeze({});
const EMPTY_CLARIFICATION: ClarificationDraft = Object.freeze({
  open: false,
  text: "",
  sentText: null,
});

function cloneRecord(value: Record<string, unknown>): Record<string, unknown> {
  try {
    return JSON.parse(JSON.stringify(value)) as Record<string, unknown>;
  } catch {
    return { ...value };
  }
}

function deleteEntriesByPrefix<T>(
  record: Record<string, T>,
  prefixes: readonly string[],
): { readonly next: Record<string, T>; readonly changed: boolean } {
  let changed = false;
  const next = { ...record };
  for (const key of Object.keys(next)) {
    if (prefixes.some((prefix) => key.startsWith(prefix))) {
      delete next[key];
      changed = true;
    }
  }
  return { next, changed };
}

/**
 * Single in-memory owner of dialog editable drafts, active/unsettled dialog
 * operations, clarification drafts, and reconciliation with server state.
 * Resolved dialogs are evicted rather than retained forever. Never writes to
 * browser storage.
 */
export class DialogStore {
  edits = $state<Record<string, DialogEditDraft>>({});
  operations = $state<Record<string, DialogOperation>>({});
  clarifications = $state<Record<string, ClarificationDraft>>({});
  dismissedNotices = $state<Record<string, true>>({});
  sessionUi = $state<Record<string, SessionDialogUiState>>({});

  private readonly api: ZavodApi;
  private readonly generateId: () => string;
  private readonly sessionGenerations: Record<string, number> = Object.create(null);
  private readonly lastKnownServerState: Record<string, DialogState> =
    Object.create(null);

  constructor(api: ZavodApi, generateId: () => string = uuidv7) {
    this.api = api;
    this.generateId = generateId;
  }

  private getSessionGeneration(sessionKey: string): number {
    return this.sessionGenerations[sessionKey] ?? 0;
  }

  private bumpSessionGeneration(sessionKey: string): void {
    this.sessionGenerations[sessionKey] = this.getSessionGeneration(sessionKey) + 1;
  }

  private setOperation(key: string, op: DialogOperation | null): void {
    if (op === null) {
      if (!(key in this.operations)) return;
      const next = { ...this.operations };
      delete next[key];
      this.operations = next;
      return;
    }
    this.operations = { ...this.operations, [key]: op };
  }

  private clearEdit(key: string): void {
    if (!(key in this.edits)) return;
    const next = { ...this.edits };
    delete next[key];
    this.edits = next;
  }

  private clearDismissed(key: string): void {
    if (!(key in this.dismissedNotices)) return;
    const next = { ...this.dismissedNotices };
    delete next[key];
    this.dismissedNotices = next;
  }

  private seedClarificationText(key: string, text: string | null): void {
    if (!text) return;
    const existing = this.clarifications[key];
    if (existing?.text) return;
    this.clarifications = {
      ...this.clarifications,
      [key]: {
        open: existing?.open ?? false,
        text,
        sentText: existing?.sentText ?? null,
      },
    };
  }

  private applyTransition(key: string, transition: DialogTransition): void {
    if (transition.operation !== undefined) {
      this.setOperation(key, transition.operation);
    }
    if (transition.clearEdit) {
      this.clearEdit(key);
    }
    if (transition.seedClarification) {
      this.seedClarificationText(key, transition.seedClarification);
    }
  }

  getEdit(nodeId: string, sessionId: string, requestId: string): DialogEditDraft {
    return this.edits[makeDialogKey(nodeId, sessionId, requestId)] ?? EMPTY_EDIT;
  }

  getOperation(
    nodeId: string,
    sessionId: string,
    requestId: string,
  ): DialogOperation | null {
    return this.operations[makeDialogKey(nodeId, sessionId, requestId)] ?? null;
  }

  getClarification(
    nodeId: string,
    sessionId: string,
    requestId: string,
  ): ClarificationDraft {
    return (
      this.clarifications[makeDialogKey(nodeId, sessionId, requestId)] ??
      EMPTY_CLARIFICATION
    );
  }

  isNoticeDismissed(nodeId: string, sessionId: string, requestId: string): boolean {
    return Boolean(this.dismissedNotices[makeDialogKey(nodeId, sessionId, requestId)]);
  }

  dismissNotice(nodeId: string, sessionId: string, requestId: string): void {
    const key = makeDialogKey(nodeId, sessionId, requestId);
    if (this.dismissedNotices[key]) return;
    this.dismissedNotices = { ...this.dismissedNotices, [key]: true };
  }

  setDialogAnswer(
    nodeId: string,
    sessionId: string,
    requestId: string,
    answer: Record<string, unknown>,
  ): void {
    const key = makeDialogKey(nodeId, sessionId, requestId);
    const current = this.edits[key] ?? EMPTY_EDIT;
    this.edits = { ...this.edits, [key]: { ...current, answer } };
    if (this.operations[key]?.kind === "failed") {
      this.setOperation(key, null);
    }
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
    const current = this.edits[key] ?? EMPTY_EDIT;
    this.edits = { ...this.edits, [key]: { ...current, rawText } };
    if (this.operations[key]?.kind === "failed") {
      this.setOperation(key, null);
    }
  }

  setUserInputDraft(
    nodeId: string,
    sessionId: string,
    requestId: string,
    questions: readonly UserInputQuestion[],
    questionId: string,
    patch: Partial<UserInputDraftValue>,
  ): void {
    if (hasSecretUserInputQuestion(questions)) return;
    const key = makeDialogKey(nodeId, sessionId, requestId);
    const current = this.edits[key] ?? EMPTY_EDIT;
    const nextMap: Record<string, UserInputDraftValue> = {
      ...(current.userInputDraft ?? {}),
      [questionId]: {
        ...(current.userInputDraft?.[questionId] ?? {}),
        ...patch,
      },
    };
    const built = buildUserInputAnswer(questions, nextMap);
    this.edits = {
      ...this.edits,
      [key]: {
        ...current,
        userInputDraft: nextMap,
        answer: built as unknown as Record<string, unknown>,
      },
    };
    if (this.operations[key]?.kind === "failed") {
      this.setOperation(key, null);
    }
  }

  setClarificationOpen(
    nodeId: string,
    sessionId: string,
    requestId: string,
    open: boolean,
  ): void {
    const key = makeDialogKey(nodeId, sessionId, requestId);
    const current = this.clarifications[key] ?? EMPTY_CLARIFICATION;
    this.clarifications = {
      ...this.clarifications,
      [key]: { ...current, open },
    };
  }

  setClarificationText(
    nodeId: string,
    sessionId: string,
    requestId: string,
    text: string,
  ): void {
    const key = makeDialogKey(nodeId, sessionId, requestId);
    const current = this.clarifications[key] ?? EMPTY_CLARIFICATION;
    this.clarifications = {
      ...this.clarifications,
      [key]: {
        ...current,
        text,
        sentText: current.sentText === text.trim() ? current.sentText : null,
      },
    };
  }

  markClarificationSent(
    nodeId: string,
    sessionId: string,
    requestId: string,
    sentText: string,
  ): void {
    const key = makeDialogKey(nodeId, sessionId, requestId);
    const current = this.clarifications[key] ?? EMPTY_CLARIFICATION;
    // Never overwrite newer text the user typed while waiting.
    this.clarifications = {
      ...this.clarifications,
      [key]: { ...current, sentText },
    };
  }

  isDeferred(nodeId: string, sessionId: string): boolean {
    return this.sessionUi[sessionAddressKey(nodeId, sessionId)]?.deferred ?? false;
  }

  setDeferred(nodeId: string, sessionId: string, deferred: boolean): void {
    const key = sessionAddressKey(nodeId, sessionId);
    const current = this.sessionUi[key] ?? { deferred: false, activeRequestId: null };
    this.sessionUi = { ...this.sessionUi, [key]: { ...current, deferred } };
  }

  getActiveQuestionId(nodeId: string, sessionId: string): string | null {
    return (
      this.sessionUi[sessionAddressKey(nodeId, sessionId)]?.activeRequestId ?? null
    );
  }

  selectQuestion(
    nodeId: string,
    sessionId: string,
    requestId: string | null,
  ): void {
    const key = sessionAddressKey(nodeId, sessionId);
    const current = this.sessionUi[key] ?? { deferred: false, activeRequestId: null };
    this.sessionUi = {
      ...this.sessionUi,
      [key]: {
        activeRequestId: requestId,
        deferred: requestId !== null ? false : current.deferred,
      },
    };
  }

  async submitDialogAnswer(
    nodeId: string,
    sessionId: string,
    requestId: string,
    answerOverride?: Record<string, unknown>,
    options?: DialogSubmitOptions,
  ): Promise<Schemas["RespondDialogResponse"] | null> {
    const key = makeDialogKey(nodeId, sessionId, requestId);
    if (isDialogOperationInFlightOrSettled(this.operations[key])) {
      return null;
    }

    const answer = Object.freeze(
      cloneRecord(answerOverride ?? this.edits[key]?.answer ?? {}),
    );
    const isSecret = Boolean(options?.isSecret);
    const summaryText = isSecret ? null : (options?.summaryText?.trim() || null);
    const attempt: FrozenDialogAttempt = Object.freeze({
      commandId: this.generateId(),
      nodeId,
      sessionId,
      requestId,
      streamId: options?.streamId ?? null,
      answer,
      summaryText,
      isSecret,
    });

    this.clearDismissed(key);
    this.setOperation(key, { kind: "submitting", attempt, wasUncertain: false });
    return this.executeRespondRequest(attempt, false);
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
    this.clearDismissed(key);
    this.setOperation(key, {
      kind: "submitting",
      attempt: current.attempt,
      wasUncertain: true,
    });
    return this.executeRespondRequest(current.attempt, true);
  }

  private async executeRespondRequest(
    attempt: FrozenDialogAttempt,
    wasUncertain: boolean,
  ): Promise<Schemas["RespondDialogResponse"] | null> {
    const sessionKey = sessionAddressKey(attempt.nodeId, attempt.sessionId);
    const gen = this.getSessionGeneration(sessionKey);
    const key = makeDialogKey(attempt.nodeId, attempt.sessionId, attempt.requestId);

    const isStillActiveAttempt = (): boolean => {
      if (this.getSessionGeneration(sessionKey) !== gen) return false;
      const op = this.operations[key];
      return op?.kind === "submitting" && op.attempt.commandId === attempt.commandId;
    };

    try {
      const res = await this.api.respondDialog(
        attempt.nodeId,
        attempt.sessionId,
        attempt.requestId,
        attempt.commandId,
        cloneRecord({ ...attempt.answer }),
      );
      if (!isStillActiveAttempt()) return res;
      this.applyTransition(
        key,
        resolveHttpReceiptTransition(attempt, res, this.lastKnownServerState[key]),
      );
      return res;
    } catch (err) {
      if (!isStillActiveAttempt()) return null;
      this.applyTransition(
        key,
        resolveHttpErrorTransition(attempt, err, wasUncertain),
      );
      return null;
    }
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
  ): void {
    const eventIndex = indexDialogEvents(events, sessionId);
    const presentKeys: Record<string, true> = Object.create(null);

    for (const dialog of dialogs) {
      if (dialog.sessionId !== sessionId) continue;
      const key = makeDialogKey(nodeId, sessionId, dialog.requestId);
      presentKeys[key] = true;
      this.lastKnownServerState[key] = dialog.state;

      const transition = reconcileDialogWithServer(
        dialog,
        this.operations[key],
        this.edits[key],
        eventIndex[dialog.requestId],
        isFreshSnapshot,
      );
      this.applyTransition(key, transition);
    }

    if (isFreshSnapshot) {
      const prefix = `${nodeId}\u0000${sessionId}\u0000`;
      for (const key of Object.keys(this.lastKnownServerState)) {
        if (key.startsWith(prefix) && !presentKeys[key]) {
          delete this.lastKnownServerState[key];
        }
      }
      for (const key of Object.keys(this.operations)) {
        if (!key.startsWith(prefix) || presentKeys[key]) continue;
        const op = this.operations[key];
        if (op) {
          this.applyTransition(key, reconcileMissingDialog(op, true));
        }
      }
    }

    const sessionKey = sessionAddressKey(nodeId, sessionId);
    const ui = this.sessionUi[sessionKey];
    if (ui) {
      const hasOpenQuestion = dialogs.some((d) => {
        if (!isAddressedQuestionDialog(d)) return false;
        if (d.state !== "pending" && d.state !== "failed") return false;
        const op = this.operations[makeDialogKey(nodeId, sessionId, d.requestId)];
        return !isDialogOperationInFlightOrSettled(op);
      });
      if (!hasOpenQuestion && (ui.deferred || ui.activeRequestId !== null)) {
        this.sessionUi = {
          ...this.sessionUi,
          [sessionKey]: { deferred: false, activeRequestId: null },
        };
      }
    }
  }

  clearSessions(nodeId: string, removedIds: readonly string[]): void {
    if (removedIds.length === 0) return;
    const prefixes: string[] = [];
    const nextUi = { ...this.sessionUi };
    let uiChanged = false;

    for (const sessionId of removedIds) {
      const sessionKey = sessionAddressKey(nodeId, sessionId);
      this.bumpSessionGeneration(sessionKey);
      if (sessionKey in nextUi) {
        delete nextUi[sessionKey];
        uiChanged = true;
      }
      prefixes.push(`${nodeId}\u0000${sessionId}\u0000`);
    }

    for (const key of Object.keys(this.lastKnownServerState)) {
      if (prefixes.some((p) => key.startsWith(p))) {
        delete this.lastKnownServerState[key];
      }
    }

    const editsRes = deleteEntriesByPrefix(this.edits, prefixes);
    const opsRes = deleteEntriesByPrefix(this.operations, prefixes);
    const clarRes = deleteEntriesByPrefix(this.clarifications, prefixes);
    const dismissedRes = deleteEntriesByPrefix(this.dismissedNotices, prefixes);

    if (editsRes.changed) this.edits = editsRes.next;
    if (opsRes.changed) this.operations = opsRes.next;
    if (clarRes.changed) this.clarifications = clarRes.next;
    if (dismissedRes.changed) this.dismissedNotices = dismissedRes.next;
    if (uiChanged) this.sessionUi = nextUi;
  }
}
