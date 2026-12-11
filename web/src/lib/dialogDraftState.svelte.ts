import type { Dialog } from "../gen/client.js";
import { isAddressedQuestionDialog } from "./dialogAnswers.js";
import {
  CLOSED_PERMISSION_UI,
  isDialogOperationInFlightOrSettled,
  makeDialogKey,
  resolveNextPermissionSelection,
  type DialogOperation,
  type SessionPermissionSelection,
} from "./dialogReconciliation.js";
import type { DialogEditDraft } from "./dialogRecoveryText.js";
import {
  getOwnRecordValue,
  hasSecretUserInputQuestion,
  type UserInputDraftValue,
  type UserInputQuestion,
} from "./dialogs.js";
import { sessionAddressKey } from "./sessionList.js";
import type {
  ClarificationResult,
  PendingSubmission,
} from "./sessionSubmission.js";

export type { SessionPermissionSelection };

export interface ClarificationDraft {
  readonly open: boolean;
  readonly text: string;
  readonly lastResult: ClarificationResult | null;
  readonly resendLocked: boolean;
}

export interface SessionDialogUiState {
  readonly deferred: boolean;
  readonly activeRequestId: string | null;
}

const EMPTY_EDIT: DialogEditDraft = Object.freeze({});
const EMPTY_CLARIFICATION: ClarificationDraft = Object.freeze({
  open: false,
  text: "",
  lastResult: null,
  resendLocked: false,
});
const EMPTY_SESSION_UI: SessionDialogUiState = Object.freeze({
  deferred: false,
  activeRequestId: null,
});

export function omitRecordKey<T>(
  record: Record<string, T>,
  key: string,
): Record<string, T> | null {
  if (!Object.hasOwn(record, key)) return null;
  const next = { ...record };
  delete next[key];
  return next;
}

export function deleteEntriesByPrefix<T>(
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

export function hasKeyWithPrefix(
  record: Record<string, unknown>,
  prefix: string,
): boolean {
  for (const key of Object.keys(record)) {
    if (key.startsWith(prefix)) return true;
  }
  return false;
}

/**
 * Cohesive in-memory owner of dialog editable drafts, clarification text,
 * dismissed notices, and active question selection/deferral UI state.
 * Owned directly by `DialogStore` with zero parallel draft copies.
 */
export class DialogDraftState {
  edits = $state<Record<string, DialogEditDraft>>({});
  clarifications = $state<Record<string, ClarificationDraft>>({});
  dismissedNotices = $state<Record<string, true>>({});
  sessionUi = $state<Record<string, SessionDialogUiState>>({});
  permissionUi = $state<Record<string, SessionPermissionSelection>>({});

  getEdit(key: string): DialogEditDraft {
    return this.edits[key] ?? EMPTY_EDIT;
  }

  patchEdit(key: string, patch: Partial<DialogEditDraft>): void {
    const current = this.edits[key] ?? EMPTY_EDIT;
    this.edits = { ...this.edits, [key]: { ...current, ...patch } };
  }

  setUserInputDraft(
    key: string,
    questions: readonly UserInputQuestion[],
    questionId: string,
    patch: Partial<UserInputDraftValue>,
  ): boolean {
    if (hasSecretUserInputQuestion(questions)) return false;
    const current = this.edits[key] ?? EMPTY_EDIT;
    const currentDraft = current.userInputDraft;
    const currentQuestionDraft = getOwnRecordValue(currentDraft, questionId);
    const nextMap: Record<string, UserInputDraftValue> = {
      ...(currentDraft ?? {}),
      [questionId]: {
        ...(currentQuestionDraft ?? {}),
        ...patch,
      },
    };
    this.edits = {
      ...this.edits,
      [key]: {
        ...current,
        userInputDraft: nextMap,
        userInputQuestions: questions,
      },
    };
    return true;
  }

  clearEdit(key: string): void {
    const next = omitRecordKey(this.edits, key);
    if (next) this.edits = next;
  }

  getClarification(key: string): ClarificationDraft {
    return this.clarifications[key] ?? EMPTY_CLARIFICATION;
  }

  setClarificationOpen(key: string, open: boolean): void {
    const current = this.clarifications[key] ?? EMPTY_CLARIFICATION;
    this.clarifications = { ...this.clarifications, [key]: { ...current, open } };
  }

  setClarificationText(key: string, text: string): void {
    const current = this.clarifications[key] ?? EMPTY_CLARIFICATION;
    if (text === current.text && Object.hasOwn(this.clarifications, key)) return;
    const keepResult =
      current.lastResult?.kind === "accepted" ||
      current.lastResult?.kind === "queued";
    this.clarifications = {
      ...this.clarifications,
      [key]: {
        ...current,
        text,
        lastResult: keepResult ? current.lastResult : null,
        resendLocked: text === current.text ? current.resendLocked : false,
      },
    };
  }

  unlockClarificationResend(key: string): void {
    const current = this.clarifications[key];
    if (!current || !current.resendLocked) return;
    this.clarifications = {
      ...this.clarifications,
      [key]: {
        ...current,
        resendLocked: false,
      },
    };
  }

  recordClarificationResult(
    key: string,
    submission: PendingSubmission,
    result: ClarificationResult,
  ): void {
    const current = this.clarifications[key];
    // Never resurrect a deleted or unopened clarification draft on a late response.
    if (!current) return;
    const acceptedOrQueued =
      result.kind === "accepted" || result.kind === "queued";
    this.clarifications = {
      ...this.clarifications,
      [key]: {
        ...current,
        lastResult: result,
        resendLocked: acceptedOrQueued && current.text === submission.text,
      },
    };
  }

  seedClarificationText(key: string, text: string | null): void {
    if (!text) return;
    const existing = this.clarifications[key];
    if (existing?.text || existing?.lastResult) return;
    this.clarifications = {
      ...this.clarifications,
      [key]: {
        open: existing?.open ?? false,
        text,
        lastResult: null,
        resendLocked: false,
      },
    };
  }

  isNoticeDismissed(key: string): boolean {
    return Boolean(this.dismissedNotices[key]);
  }

  dismissNotice(key: string): void {
    if (this.dismissedNotices[key]) return;
    this.dismissedNotices = { ...this.dismissedNotices, [key]: true };
  }

  clearDismissed(key: string): void {
    const next = omitRecordKey(this.dismissedNotices, key);
    if (next) this.dismissedNotices = next;
  }

  isDeferred(sessionKey: string): boolean {
    return this.sessionUi[sessionKey]?.deferred ?? false;
  }

  setDeferred(sessionKey: string, deferred: boolean): void {
    const current = this.sessionUi[sessionKey] ?? EMPTY_SESSION_UI;
    this.sessionUi = { ...this.sessionUi, [sessionKey]: { ...current, deferred } };
  }

  getActiveQuestionId(sessionKey: string): string | null {
    return this.sessionUi[sessionKey]?.activeRequestId ?? null;
  }

  getOpenedPermissionId(sessionKey: string): string | null {
    const selection = this.permissionUi[sessionKey];
    return selection?.kind === "open" ? selection.requestId : null;
  }

  openPermission(sessionKey: string, requestId: string): void {
    const current = this.permissionUi[sessionKey];
    if (current?.kind === "open" && current.requestId === requestId) return;
    this.permissionUi = {
      ...this.permissionUi,
      [sessionKey]: { kind: "open", requestId },
    };
  }

  collapsePermission(sessionKey: string, force = false): void {
    const current = this.permissionUi[sessionKey];
    if (current?.kind === "closed") return;
    if (!force && current?.kind !== "open") return;
    this.permissionUi = {
      ...this.permissionUi,
      [sessionKey]: CLOSED_PERMISSION_UI,
    };
  }

  selectQuestion(sessionKey: string, requestId: string | null): void {
    const current = this.sessionUi[sessionKey] ?? EMPTY_SESSION_UI;
    this.sessionUi = {
      ...this.sessionUi,
      [sessionKey]: {
        activeRequestId: requestId,
        deferred: requestId !== null ? false : current.deferred,
      },
    };
  }

  reconcileSessionUi(
    nodeId: string,
    sessionId: string,
    dialogs: readonly Dialog[],
    operations: Record<string, DialogOperation>,
  ): void {
    const sessionKey = sessionAddressKey(nodeId, sessionId);
    const ui = this.sessionUi[sessionKey];
    if (!ui) return;
    const hasOpenQuestion = dialogs.some((d) => {
      if (!isAddressedQuestionDialog(d)) return false;
      if (d.state !== "pending" && d.state !== "failed") return false;
      const op = operations[makeDialogKey(nodeId, sessionId, d.requestId)];
      return !isDialogOperationInFlightOrSettled(op);
    });
    if (!hasOpenQuestion && (ui.deferred || ui.activeRequestId !== null)) {
      this.sessionUi = { ...this.sessionUi, [sessionKey]: EMPTY_SESSION_UI };
    }
  }

  reconcilePermissionUi(
    nodeId: string,
    sessionId: string,
    dialogs: readonly Dialog[],
    operations: Record<string, DialogOperation>,
    snapshotReady: boolean,
  ): void {
    const sessionKey = sessionAddressKey(nodeId, sessionId);
    const prev = this.permissionUi[sessionKey];
    const next = resolveNextPermissionSelection(
      prev,
      nodeId,
      sessionId,
      dialogs,
      operations,
      snapshotReady,
    );
    if (next === undefined) return;
    if (next === null) {
      const updated = omitRecordKey(this.permissionUi, sessionKey);
      if (updated) this.permissionUi = updated;
      return;
    }
    if (
      prev &&
      prev.kind === next.kind &&
      (prev.kind !== "open" ||
        (next.kind === "open" && prev.requestId === next.requestId))
    ) {
      return;
    }
    this.permissionUi = { ...this.permissionUi, [sessionKey]: next };
  }

  clearSessions(
    sessionKeys: readonly string[],
    prefixes: readonly string[],
  ): void {
    let uiChanged = false;
    let permUiChanged = false;
    const nextUi = { ...this.sessionUi };
    const nextPermUi = { ...this.permissionUi };
    for (const sessionKey of sessionKeys) {
      if (Object.hasOwn(nextUi, sessionKey)) {
        delete nextUi[sessionKey];
        uiChanged = true;
      }
      if (Object.hasOwn(nextPermUi, sessionKey)) {
        delete nextPermUi[sessionKey];
        permUiChanged = true;
      }
    }
    const editsRes = deleteEntriesByPrefix(this.edits, prefixes);
    const clarRes = deleteEntriesByPrefix(this.clarifications, prefixes);
    const dismissedRes = deleteEntriesByPrefix(this.dismissedNotices, prefixes);

    if (editsRes.changed) this.edits = editsRes.next;
    if (clarRes.changed) this.clarifications = clarRes.next;
    if (dismissedRes.changed) this.dismissedNotices = dismissedRes.next;
    if (uiChanged) this.sessionUi = nextUi;
    if (permUiChanged) this.permissionUi = nextPermUi;
  }
}
