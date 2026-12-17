import type { Dialog, Schemas } from "../gen/client.js";
import type { ApiErrorCode } from "./api.js";
import {
  classifyDialogSubmitError,
  classifyDialogSubmitResponse,
  formatUserInputAnswerSummary,
  isAddressedQuestionDialog,
  type DialogEventEvidence,
  type DialogState,
} from "./dialogAnswers.js";
import {
  buildRecoveryCopyText,
  extractUnsentText,
  type DialogEditDraft,
} from "./dialogRecoveryText.js";
import { isUserInputSecretBlocked } from "./dialogs.js";
import { isMCPElicitation } from "./mcp-elicitation.js";
import {
  isPermissionDialog,
  isPermissionSecretBlocked,
} from "./permissionDialogs.js";

export { buildRecoveryCopyText, extractUnsentText, type DialogEditDraft };

export interface FrozenDialogAttempt {
  readonly commandId: string;
  readonly nodeId: string;
  readonly sessionId: string;
  readonly requestId: string;
  readonly streamId: string | null;
  readonly answer: Readonly<Record<string, unknown>>;
  readonly exactAnswerJson?: string;
  readonly summaryText: string | null;
  readonly isSecret: boolean;
}

export type DialogOperation =
  | {
      readonly kind: "submitting";
      readonly attempt: FrozenDialogAttempt;
      readonly wasUncertain: boolean;
    }
  | {
      readonly kind: "dispatching";
      readonly attempt: FrozenDialogAttempt;
    }
  | {
      readonly kind: "accepted";
      readonly attempt: FrozenDialogAttempt;
    }
  | {
      readonly kind: "network_uncertain";
      readonly attempt: FrozenDialogAttempt;
      readonly message: string;
      readonly code: ApiErrorCode;
      readonly serverStateNote?: string;
    }
  | {
      readonly kind: "owner_uncertain";
      readonly message: string;
      readonly preservedText: string | null;
      readonly isSecret: boolean;
    }
  | {
      readonly kind: "failed";
      readonly message: string;
      readonly code: ApiErrorCode | null;
    }
  | {
      readonly kind: "closed";
      readonly reason: string;
      readonly preservedText: string | null;
      readonly isSecret: boolean;
    };

export interface DialogTransition {
  /** `undefined` leaves the existing operation unchanged; `null` evicts it. */
  readonly operation?: DialogOperation | null;
  readonly clearEdit?: boolean;
  readonly seedClarification?: string | null;
}

const NO_CHANGE: DialogTransition = Object.freeze({});

const OWNER_UNCERTAIN_MESSAGE =
  "Неизвестно, получил ли исполнитель ответ. Автоматический повтор не выполняется.";
const OTHER_CLIENT_ANSWERED_REASON = "На вопрос уже ответили в другом окне.";
const OTHER_CLIENT_PERMISSION_ANSWERED_REASON =
  "На запрос разрешения уже ответили в другом окне.";
const LEGACY_DISPATCH_ANSWERED_REASON =
  "Вопрос отмечен как отвеченный, но узел не вернул идентификатор команды — проверьте ответ в истории.";
const DELIVERY_FAILED_MESSAGE =
  "Ответ не доставлен исполнителю. Можно исправить и отправить снова.";
const DIALOG_NOT_FOUND_REASON = "Вопрос больше не найден в сессии.";
const NETWORK_UNCERTAIN_CLOSED_NOTE =
  "На сервере вопрос уже закрыт. Повторная отправка тем же ключом покажет, принят ли ваш ответ, без создания дубля.";
const NETWORK_UNCERTAIN_MISSING_NOTE =
  "Вопрос больше не найден в сессии. Повторная отправка тем же ключом покажет, принят ли ваш ответ, без создания дубля.";

export function makeDialogKey(
  nodeId: string,
  sessionId: string,
  requestId: string,
): string {
  return `${nodeId}\u0000${sessionId}\u0000${requestId}`;
}

export function isDialogOperationInFlightOrSettled(
  op: DialogOperation | null | undefined,
): boolean {
  if (!op) return false;
  return (
    op.kind === "submitting" ||
    op.kind === "dispatching" ||
    op.kind === "accepted" ||
    op.kind === "network_uncertain" ||
    op.kind === "owner_uncertain"
  );
}

export function isDialogReadyForDecision(
  dialog: Dialog,
  op: DialogOperation | null | undefined,
): boolean {
  if (dialog.state !== "pending" && dialog.state !== "failed") return false;
  return !isDialogOperationInFlightOrSettled(op) && op?.kind !== "closed";
}

export function isDialogInFlight(
  dialog: Dialog,
  op: DialogOperation | null | undefined,
): boolean {
  if (
    dialog.state === "answered" ||
    dialog.state === "cancelled" ||
    dialog.state === "expired" ||
    dialog.state === "uncertain"
  ) {
    return false;
  }
  if (op?.kind === "submitting" || op?.kind === "dispatching") return true;
  return dialog.state === "answering";
}

/**
 * Returns true when at least one permission dialog is currently rendered by
 * `PermissionDock` (either ready for a decision or in-flight).
 */
export function hasActivePermissionSurface(
  dialogs: readonly Dialog[],
  getOperation: (requestId: string) => DialogOperation | null,
): boolean {
  return dialogs.some((d) => {
    if (!isPermissionDialog(d)) return false;
    const op = getOperation(d.requestId);
    return isDialogInFlight(d, op) || isDialogReadyForDecision(d, op);
  });
}

export type SessionPermissionSelection =
  | { readonly kind: "open"; readonly requestId: string }
  | { readonly kind: "closed" };

export const CLOSED_PERMISSION_UI: SessionPermissionSelection = Object.freeze({
  kind: "closed",
});

export function resolveNextPermissionSelection(
  prev: SessionPermissionSelection | undefined,
  nodeId: string,
  sessionId: string,
  dialogs: readonly Dialog[],
  operations: Record<string, DialogOperation>,
  snapshotReady: boolean,
): SessionPermissionSelection | null | undefined {
  const readyIds: string[] = [];
  let inFlightCount = 0;
  for (const d of dialogs) {
    if (d.sessionId !== sessionId || !isPermissionDialog(d)) continue;
    const op = operations[makeDialogKey(nodeId, sessionId, d.requestId)];
    if (isDialogReadyForDecision(d, op)) {
      readyIds.push(d.requestId);
    } else if (isDialogInFlight(d, op)) {
      inFlightCount += 1;
    }
  }

  // Once all permissions in the current burst have settled (nothing ready or in flight),
  // reset any prior gate lock so the next standalone permission opens directly in 1 click.
  if (readyIds.length === 0 && inFlightCount === 0) {
    if (!snapshotReady) return undefined;
    return prev !== undefined ? null : undefined;
  }

  if (prev?.kind === "closed") return prev;

  if (prev?.kind === "open") {
    return readyIds.includes(prev.requestId) ? prev : CLOSED_PERMISSION_UI;
  }

  if (!snapshotReady) return undefined;
  if (readyIds.length !== 1 || inFlightCount > 0) {
    return CLOSED_PERMISSION_UI;
  }

  const singleReadyId = readyIds[0];
  const prefix = makeDialogKey(nodeId, sessionId, "");
  const allowedKey = makeDialogKey(nodeId, sessionId, singleReadyId);
  let nonPermissionKeys: Set<string> | null = null;
  for (const [key, op] of Object.entries(operations)) {
    if (!key.startsWith(prefix) || key === allowedKey) continue;
    if (op.kind !== "submitting" && op.kind !== "dispatching") continue;
    if (nonPermissionKeys === null) {
      nonPermissionKeys = new Set<string>();
      for (const d of dialogs) {
        if (d.sessionId === sessionId && !isPermissionDialog(d)) {
          nonPermissionKeys.add(makeDialogKey(nodeId, sessionId, d.requestId));
        }
      }
    }
    if (!nonPermissionKeys.has(key)) return CLOSED_PERMISSION_UI;
  }

  return { kind: "open", requestId: singleReadyId };
}

function makeClosedTransition(
  reason: string,
  preservedText: string | null,
  isSecret: boolean,
): DialogTransition {
  return {
    operation: {
      kind: "closed",
      reason,
      preservedText: isSecret ? null : preservedText,
      isSecret,
    },
    clearEdit: true,
  };
}

function makeOwnerUncertainTransition(
  message: string,
  preservedText: string | null,
  seedClarification: string | null,
  isSecret: boolean,
): DialogTransition {
  const safePreserved = isSecret ? null : preservedText;
  const safeClarification = isSecret ? null : seedClarification;
  return {
    operation: {
      kind: "owner_uncertain",
      message,
      preservedText: safePreserved,
      isSecret,
    },
    clearEdit: true,
    seedClarification: safeClarification,
  };
}

function preservedFromAttemptOrEdit(
  dialog: Dialog,
  op: DialogOperation | undefined,
  edit: DialogEditDraft | undefined,
  isSecret: boolean,
): { readonly secret: boolean; readonly text: string | null } {
  const attempt = op && "attempt" in op ? op.attempt : null;
  const secret = isSecret || Boolean(attempt?.isSecret);
  if (secret) {
    return { secret: true, text: null };
  }
  const text = buildRecoveryCopyText(attempt?.summaryText, edit, {
    dialog,
    isSecret: false,
  });
  return { secret: false, text };
}

function hasAlternativeEdit(
  attempt: FrozenDialogAttempt,
  edit: DialogEditDraft | undefined,
): boolean {
  if (!edit || attempt.isSecret) return false;
  const recovery = buildRecoveryCopyText(attempt.summaryText, edit, {
    isSecret: false,
  });
  if (!recovery) return false;
  if (attempt.summaryText) return recovery !== attempt.summaryText;
  return Boolean(edit.userInputDraft);
}

export function resolveHttpReceiptTransition(
  attempt: FrozenDialogAttempt,
  res: Schemas["RespondDialogResponse"],
  lastKnownServerState: DialogState | undefined,
  edit?: DialogEditDraft,
): DialogTransition {
  const recoveryText = (): string | null =>
    buildRecoveryCopyText(attempt.summaryText, edit, {
      isSecret: attempt.isSecret,
    });

  // Never accept a receipt for a different request or commandId.
  if (res.requestId !== attempt.requestId || res.commandId !== attempt.commandId) {
    return makeClosedTransition(
      "Получена квитанция от другой команды — проверьте состояние вопроса в истории.",
      recoveryText(),
      attempt.isSecret,
    );
  }

  const outcome = classifyDialogSubmitResponse(res);
  switch (outcome.kind) {
    case "resolved":
      // If the latest observed snapshot already confirmed "answered" (e.g. legacy
      // node WS arrived before HTTP or same-key retry after server close), evict
      // immediately. Otherwise keep an addressed "accepted" marker until WS or a
      // fresh snapshot reconciles the dialog out of pending/failed.
      return lastKnownServerState === "answered"
        ? { operation: null, clearEdit: true }
        : { operation: { kind: "accepted", attempt }, clearEdit: true };
    case "dispatching":
      return {
        operation: { kind: "dispatching", attempt },
        ...(hasAlternativeEdit(attempt, edit) ? {} : { clearEdit: true }),
      };
    case "owner_uncertain":
      return makeOwnerUncertainTransition(
        outcome.message,
        recoveryText(),
        attempt.summaryText,
        attempt.isSecret,
      );
    case "closed":
      return makeClosedTransition(
        outcome.reason,
        recoveryText(),
        attempt.isSecret,
      );
    case "failed":
      // Pre-delivery failure keeps editable draft so user can fix and resend.
      return {
        operation: {
          kind: "failed",
          message: outcome.message,
          code: null,
        },
      };
  }
}

export function resolveHttpErrorTransition(
  attempt: FrozenDialogAttempt,
  err: unknown,
  wasUncertain: boolean,
  edit?: DialogEditDraft,
): DialogTransition {
  const parsed = classifyDialogSubmitError(err);
  const isUncertain =
    parsed.kind === "network_uncertain" || (wasUncertain && parsed.isUncertain);

  if (isUncertain) {
    return {
      operation: {
        kind: "network_uncertain",
        attempt,
        message: parsed.message,
        code: parsed.code,
      },
    };
  }
  if (parsed.kind === "conflict" || parsed.kind === "closed") {
    const recoveryText = buildRecoveryCopyText(attempt.summaryText, edit, {
      isSecret: attempt.isSecret,
    });
    return makeClosedTransition(
      parsed.message,
      recoveryText,
      attempt.isSecret,
    );
  }
  return {
    operation: {
      kind: "failed",
      message: parsed.message,
      code: parsed.code,
    },
  };
}

export function reconcileDialogWithServer(
  dialog: Dialog,
  op: DialogOperation | undefined,
  edit: DialogEditDraft | undefined,
  evInfo: DialogEventEvidence | undefined,
  isFreshSnapshot: boolean,
  dialogAnswerMode?: Schemas["DialogAckMode"],
): DialogTransition {
  const isSecret =
    isUserInputSecretBlocked(dialog) || isPermissionSecretBlocked(dialog);
  const isPerm = isPermissionDialog(dialog);
  const otherClientReason = isPerm
    ? OTHER_CLIENT_PERMISSION_ANSWERED_REASON
    : OTHER_CLIENT_ANSWERED_REASON;

  if (dialog.state === "uncertain") {
    if (op?.kind === "owner_uncertain") return NO_CHANGE;
    const attempt = op && "attempt" in op ? op.attempt : null;
    const secret = isSecret || Boolean(attempt?.isSecret);
    const sentSummary = secret
      ? null
      : formatUserInputAnswerSummary(dialog) || attempt?.summaryText || null;
    const recoveryText = secret
      ? null
      : buildRecoveryCopyText(sentSummary, edit, { dialog, isSecret: false });
    return makeOwnerUncertainTransition(
      OWNER_UNCERTAIN_MESSAGE,
      recoveryText,
      sentSummary,
      secret,
    );
  }

  if (dialog.state === "answered") {
    const answeredCommandId =
      evInfo?.latestState === "answered" ? evInfo.latestCommandId : undefined;

    if (op && "attempt" in op) {
      if (answeredCommandId && answeredCommandId === op.attempt.commandId) {
        return { operation: null, clearEdit: true };
      }
      if (answeredCommandId && answeredCommandId !== op.attempt.commandId) {
        const { secret, text } = preservedFromAttemptOrEdit(
          dialog,
          op,
          edit,
          isSecret,
        );
        return makeClosedTransition(otherClientReason, text, secret);
      }
      if (op.kind === "accepted") {
        // HTTP already confirmed our exact commandId was accepted; evict cleanly
        // even on legacy nodes or snapshots without event commandId.
        return { operation: null, clearEdit: true };
      }
      if (op.kind === "network_uncertain") {
        if (op.serverStateNote === NETWORK_UNCERTAIN_CLOSED_NOTE) {
          return NO_CHANGE;
        }
        return {
          operation: { ...op, serverStateNote: NETWORK_UNCERTAIN_CLOSED_NOTE },
        };
      }
      if (op.kind === "dispatching") {
        if (dialogAnswerMode === "written_to_stdin") {
          return { operation: null, clearEdit: true };
        }
        const { secret, text } = preservedFromAttemptOrEdit(
          dialog,
          op,
          edit,
          isSecret,
        );
        return makeClosedTransition(LEGACY_DISPATCH_ANSWERED_REASON, text, secret);
      }
      // When op.kind === "submitting" without WS commandId, wait for HTTP receipt.
      return NO_CHANGE;
    }

    if (op?.kind === "failed" || edit) {
      const unsent = isSecret ? null : extractUnsentText(dialog, edit);
      if (unsent) {
        return makeClosedTransition(otherClientReason, unsent, isSecret);
      }
      return {
        ...(op?.kind === "failed" ? { operation: null } : {}),
        clearEdit: Boolean(edit),
      };
    }
    return NO_CHANGE;
  }

  if (dialog.state === "cancelled" || dialog.state === "expired") {
    const reason = isPerm
      ? dialog.state === "cancelled"
        ? "Запрос разрешения отменён."
        : "Срок действия запроса разрешения истёк."
      : dialog.state === "cancelled"
        ? "Вопрос отменён."
        : "Срок действия вопроса истёк.";
    if (op?.kind === "network_uncertain") {
      if (op.serverStateNote === reason) return NO_CHANGE;
      return { operation: { ...op, serverStateNote: reason } };
    }
    if (op && op.kind !== "closed") {
      const { secret, text } = preservedFromAttemptOrEdit(
        dialog,
        op,
        edit,
        isSecret,
      );
      return makeClosedTransition(reason, text, secret);
    }
    if (!op && edit) {
      const unsent = isSecret ? null : extractUnsentText(dialog, edit);
      if (unsent) {
        return makeClosedTransition(reason, unsent, isSecret);
      }
      return { clearEdit: true };
    }
    return NO_CHANGE;
  }

  if (dialog.state === "failed" && op && "attempt" in op) {
    const matchesOtherCommand =
      evInfo?.latestCommandId !== undefined &&
      evInfo.latestCommandId !== op.attempt.commandId;
    const matchesOurFailure =
      evInfo?.latestState === "failed" &&
      evInfo.latestCommandId === op.attempt.commandId;
    const matchesLegacyDispatchFailure =
      op.kind === "dispatching" && !matchesOtherCommand;
    const failedInFreshSnapshot =
      isFreshSnapshot &&
      (op.kind === "accepted" || op.kind === "dispatching") &&
      !matchesOtherCommand;

    if (
      matchesOurFailure ||
      matchesLegacyDispatchFailure ||
      failedInFreshSnapshot
    ) {
      return {
        operation: {
          kind: "failed",
          message: DELIVERY_FAILED_MESSAGE,
          code: null,
        },
      };
    }
  }

  if (dialog.state === "pending" && op && "attempt" in op) {
    const matchesOtherCommand =
      evInfo?.latestCommandId !== undefined &&
      evInfo.latestCommandId !== op.attempt.commandId;
    const matchesOurReopen =
      evInfo?.latestState === "pending" &&
      evInfo.latestCommandId === op.attempt.commandId;
    const reopenedInFreshSnapshot =
      isFreshSnapshot &&
      (op.kind === "accepted" || op.kind === "dispatching") &&
      !matchesOtherCommand;

    if (matchesOurReopen || reopenedInFreshSnapshot) {
      return {
        operation: {
          kind: "failed",
          message: DELIVERY_FAILED_MESSAGE,
          code: null,
        },
      };
    }
  }

  return NO_CHANGE;
}

export function reconcileMissingDialog(
  op: DialogOperation,
  isFreshSnapshot: boolean,
  edit?: DialogEditDraft,
): DialogTransition {
  if (!isFreshSnapshot) return NO_CHANGE;
  switch (op.kind) {
    case "accepted":
    case "failed":
      return { operation: null, clearEdit: true };
    case "dispatching":
      return makeClosedTransition(
        DIALOG_NOT_FOUND_REASON,
        buildRecoveryCopyText(op.attempt.summaryText, edit, {
          isSecret: op.attempt.isSecret,
        }),
        op.attempt.isSecret,
      );
    case "network_uncertain":
      if (op.serverStateNote === NETWORK_UNCERTAIN_MISSING_NOTE) {
        return NO_CHANGE;
      }
      return {
        operation: { ...op, serverStateNote: NETWORK_UNCERTAIN_MISSING_NOTE },
      };
    default:
      return NO_CHANGE;
  }
}

/**
 * Returns true when an active interactive dialog popup (non-deferred Question
 * card, Permission card/gate, or MCP elicitation) is visible above the composer.
 */
export function hasActiveDialogPopup(input: {
  readonly dialogs: readonly Dialog[];
  readonly openDialogs: readonly Dialog[];
  readonly questionDeferred: boolean;
  readonly getOperation: (requestId: string) => DialogOperation | null;
}): boolean {
  if (hasActivePermissionSurface(input.dialogs, input.getOperation)) {
    return true;
  }
  if (
    !input.questionDeferred &&
    input.dialogs.some(
      (d) =>
        isAddressedQuestionDialog(d) &&
        isDialogReadyForDecision(d, input.getOperation(d.requestId)),
    )
  ) {
    return true;
  }
  return input.openDialogs.some((d) => {
    if (!isMCPElicitation(d) || isAddressedQuestionDialog(d)) return false;
    return input.getOperation(d.requestId)?.kind !== "accepted";
  });
}

export function hasVisibleDialogSurface(input: {
  readonly dialogs: readonly Dialog[];
  readonly openDialogs: readonly Dialog[];
  readonly hasVisibleOperations: boolean;
  readonly getOperation: (requestId: string) => DialogOperation | null;
  readonly isNoticeDismissed: (requestId: string) => boolean;
}): boolean {
  if (input.hasVisibleOperations) return true;
  if (
    input.openDialogs.some((d) => {
      if (isAddressedQuestionDialog(d)) return false;
      const op = input.getOperation(d.requestId);
      if (op?.kind === "accepted") return false;
      if (
        isPermissionDialog(d) &&
        d.state === "uncertain" &&
        op?.kind !== "network_uncertain" &&
        input.isNoticeDismissed(d.requestId)
      ) {
        return false;
      }
      return true;
    })
  ) {
    return true;
  }
  return input.dialogs.some((d) => {
    if (!isAddressedQuestionDialog(d)) return false;
    const op = input.getOperation(d.requestId);
    const dismissed = input.isNoticeDismissed(d.requestId);
    if (op?.kind === "network_uncertain") return true;
    if ((d.state === "uncertain" || op?.kind === "owner_uncertain") && !dismissed) {
      return true;
    }
    if (op?.kind === "closed" && !dismissed) return true;
    if (
      op?.kind === "submitting" ||
      op?.kind === "dispatching" ||
      op?.kind === "accepted"
    ) {
      return false;
    }
    return d.state === "pending" || d.state === "failed";
  });
}
