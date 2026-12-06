import type { AttachmentRef, NodeInfo, Schemas } from "../gen/client.js";
import { ApiError, supportsFirstSendRecovery } from "./api.js";
import {
  isDeliveryState,
  isNonEmptyString,
  type ValidatedCreateSessionResponse,
  type ValidatedSubmitInputResponse,
} from "./firstSendApi.js";
import {
  classifyFirstSendError,
  nextKeyConflict,
  resolveUploadFailureStatus,
} from "./firstSendRecovery.js";
import type {
  FirstSendAttempt,
  FirstSendFile,
  FirstSendInputState,
  FrozenPendingInput,
} from "./firstSendState.js";

export const LEGACY_NODE_NOTICE =
  "Эта машина не поддерживает проверку статуса после обрыва. Загрузка файлов идёт без сверки.";
export const LEGACY_ATTEMPT_UPGRADED_NOTICE =
  "Эта попытка начата до появления сверки на машине, поэтому проверка статуса для неё недоступна. Завершите её без сверки или начните заново.";
export const RECOVERY_DOWNGRADED_NOTICE =
  "Эта машина временно не поддерживает проверку статуса после обрыва. Повтор загрузки заблокирован до возврата поддержки.";

export function resolveLegacyNodeLimitationNotice(
  attempt: FirstSendAttempt | null,
  node: NodeInfo | undefined,
): string | null {
  if (attempt && !attempt.supportsRecovery) {
    return node && supportsFirstSendRecovery(node)
      ? LEGACY_ATTEMPT_UPGRADED_NOTICE
      : LEGACY_NODE_NOTICE;
  }
  if (!node || supportsFirstSendRecovery(node)) return null;
  return attempt?.supportsRecovery ? RECOVERY_DOWNGRADED_NOTICE : LEGACY_NODE_NOTICE;
}

export function assertCreateSessionResponse(
  res: ValidatedCreateSessionResponse,
  expectedCommandId: string,
): string {
  if (res.commandId !== expectedCommandId || !isNonEmptyString(res.session?.id)) {
    throw new ApiError(200, "invalid_response", "Mismatched createSession response");
  }
  return res.session.id;
}

export function assertCreationReceiptResponse(
  receipt: Schemas["CreationReceipt"],
): string {
  if (!isNonEmptyString(receipt.sessionId)) {
    throw new ApiError(200, "invalid_response", "Invalid creation receipt");
  }
  return receipt.sessionId;
}

export function assertUploadResponse(
  ref: AttachmentRef | null | undefined,
  attachmentId: string,
  usePut: boolean,
): AttachmentRef {
  if (!isNonEmptyString(ref?.id) || (usePut && ref.id !== attachmentId)) {
    throw new ApiError(200, "invalid_response", "Mismatched attachmentId");
  }
  return ref;
}

export function assertReconcileUploadResponse(
  ref: AttachmentRef,
  attachmentId: string,
): AttachmentRef {
  if (ref.id !== attachmentId || !isNonEmptyString(ref.name)) {
    throw new ApiError(200, "invalid_response", "Mismatched attachmentId");
  }
  return ref;
}

export function assertSubmitInputResponse(
  res: ValidatedSubmitInputResponse,
  expectedCommandId: string,
): void {
  if (
    res.commandId !== expectedCommandId ||
    res.mode !== "send" ||
    res.accepted !== true ||
    (res.deliveryState !== undefined && !isNonEmptyString(res.deliveryAttemptId))
  ) {
    throw new ApiError(200, "invalid_response", "Invalid submitInput response");
  }
}

export function assertInputReceiptResponse(
  receipt: Schemas["InputReceipt"],
  expectedSessionId: string,
): void {
  if (
    receipt.sessionId !== expectedSessionId ||
    !isNonEmptyString(receipt.deliveryAttemptId) ||
    !isDeliveryState(receipt.deliveryState)
  ) {
    throw new ApiError(200, "invalid_response", "Mismatched input receipt");
  }
}

export function applyCreateFailure(
  cur: FirstSendAttempt,
  err: unknown,
): {
  readonly nextAttempt: FirstSendAttempt | null;
  readonly reason: string;
} {
  const classified = classifyFirstSendError(
    err,
    "create",
    cur.supportsRecovery,
    cur.createUncertain,
  );
  const nextCreateConflict = nextKeyConflict(cur.createConflict, classified);
  if (
    cur.createUncertain ||
    cur.createConflict !== null ||
    classified.isUncertain ||
    classified.isConflict
  ) {
    return {
      nextAttempt: {
        ...cur,
        createUncertain: true,
        createConflict: nextCreateConflict,
        issue: classified.issue,
      },
      reason: classified.issue.message,
    };
  }
  return {
    nextAttempt: null,
    reason: classified.issue.message,
  };
}

export function applyUploadFailure(
  prevStatus: FirstSendFile["status"],
  err: unknown,
  usePut: boolean,
): {
  readonly patch: Partial<FirstSendFile>;
  readonly reason: string;
} {
  const classified = classifyFirstSendError(err, "upload", usePut);
  const nextStatus = resolveUploadFailureStatus(prevStatus, classified, usePut);
  return {
    patch: {
      status: nextStatus,
      ref: null,
      ...(nextStatus === "integrity_conflict" ? { reattached: false } : {}),
      issue: classified.issue,
    },
    reason: classified.issue.message,
  };
}

export function applyUploadReconcileFailure(
  item: FirstSendFile,
  err: unknown,
): {
  readonly patch: Partial<FirstSendFile>;
  readonly shouldPersist: boolean;
} {
  const classified = classifyFirstSendError(err, "upload_reconcile", true);
  if (classified.isIntegrityConflict) {
    return {
      patch: {
        status: "integrity_conflict",
        ref: null,
        reattached: false,
        issue: classified.issue,
      },
      shouldPersist: true,
    };
  }
  if (classified.isNotFound) {
    return {
      patch: {
        status:
          item.status === "missing_after_reload" ? "missing_after_reload" : "uncertain",
        ref: null,
        issue: classified.issue,
      },
      shouldPersist: true,
    };
  }
  return {
    patch: { issue: classified.issue },
    shouldPersist: false,
  };
}

export function applyInputFailure(
  cur: FirstSendAttempt,
  prevInput: FirstSendInputState,
  pending: FrozenPendingInput,
  reuseLostKey: boolean,
  err: unknown,
): {
  readonly nextAttempt: FirstSendAttempt;
  readonly reason: string;
} {
  const hadPriorUncertainty = prevInput.kind === "uncertain";
  const prevConflict = prevInput.kind === "uncertain" ? prevInput.conflict : undefined;
  const classified = classifyFirstSendError(
    err,
    "input",
    cur.supportsRecovery,
    hadPriorUncertainty,
  );
  const isReliableBusyRejection =
    !hadPriorUncertainty && classified.conflictReason === "session_busy";
  const keepUncertain =
    hadPriorUncertainty ||
    classified.isUncertain ||
    (classified.isConflict && !isReliableBusyRejection);
  const nextInputConflict = nextKeyConflict(prevConflict, classified);
  const clearPending = reuseLostKey || nextInputConflict === "confirmed";

  return {
    nextAttempt: {
      ...cur,
      input: keepUncertain
        ? {
            kind: "uncertain",
            commandId: pending.commandId,
            pending: clearPending ? null : pending,
            ...(nextInputConflict ? { conflict: nextInputConflict } : {}),
          }
        : { kind: "rejected" },
      issue: classified.issue,
    },
    reason: classified.issue.message,
  };
}
