import type {
  AttachmentRef,
  QueuedMessage,
  Schemas,
  StreamEvent,
} from "../gen/client.js";
import {
  ApiError,
  isUncertainWriteError,
  type ApiErrorCode,
  type ValidatedSubmitInputResponse,
  type ZavodApi,
} from "./api.js";
import { PAYLOAD_TOO_LARGE_INPUT_MESSAGE } from "./attachmentBudget.js";
import {
  isRestartRequiredError,
  RESTART_REQUIRED_ACTION_MESSAGE,
} from "./queuePresentation.js";

export type InputMode = Schemas["InputMode"];

export type ClarificationResult =
  | { readonly kind: "queued"; readonly mode: "queue" }
  | { readonly kind: "accepted"; readonly mode: "steer" | "send" }
  | {
      readonly kind: "not_sent" | "rejected";
      readonly mode: InputMode;
      readonly message: string;
    };

export const CONTINUE_MESSAGE_TEXT = "Продолжай";

/**
 * Immutable operation record frozen before the HTTP request is sent.
 * Keeps target address, key, mode, optional guarded turnId, and payload intact
 * across retries, turn changes, late responses, and future reload reconciliation.
 */
export interface PendingSubmission {
  readonly commandId: string;
  readonly nodeId: string;
  readonly sessionId: string;
  readonly mode: InputMode;
  readonly expectedTurnId?: string;
  readonly text: string;
  readonly attachments: readonly AttachmentRef[];
  readonly secretFileIds?: readonly string[];
  readonly fromDraft: boolean;
  readonly dialogRequestId?: string;
  readonly requestSeq: number;
  readonly draftEditSeq?: number;
  readonly stopEpoch?: number;
}

export const SUBMISSION_NOT_SENT_MESSAGE =
  "Запись сообщения исполнителю не состоялась. Проверьте ленту перед повторной отправкой.";

export const SUBMISSION_OWNER_UNCERTAIN_MESSAGE =
  "Исход отправки по квитанции неизвестен. Сверьте ленту перед повторной отправкой.";

export type SubmissionResponseOutcome =
  | { readonly kind: "accepted"; readonly deliveryAttemptId?: string }
  | { readonly kind: "dispatching"; readonly deliveryAttemptId?: string }
  | {
      readonly kind: "not_sent";
      readonly message: string;
      readonly deliveryAttemptId?: string;
    }
  | {
      readonly kind: "owner_uncertain";
      readonly message: string;
      readonly deliveryAttemptId?: string;
    };

export interface NormalizedSubmitError {
  readonly message: string;
  readonly code: ApiErrorCode;
  readonly isUncertain: boolean;
  readonly restartRequired?: boolean;
}

export function freezePendingSubmission(params: {
  readonly commandId: string;
  readonly nodeId: string;
  readonly sessionId: string;
  readonly mode: InputMode;
  readonly expectedTurnId?: string;
  readonly text: string;
  readonly attachments: readonly AttachmentRef[];
  readonly secretFileIds?: readonly string[];
  readonly fromDraft: boolean;
  readonly dialogRequestId?: string;
  readonly requestSeq: number;
  readonly draftEditSeq?: number;
  readonly stopEpoch?: number;
}): PendingSubmission {
  const frozenAttachments = Object.freeze(
    params.attachments.map((att) => Object.freeze({ ...att })),
  );
  const frozenSecretFileIds =
    params.secretFileIds && params.secretFileIds.length > 0
      ? Object.freeze([...params.secretFileIds])
      : undefined;
  return Object.freeze({
    commandId: params.commandId,
    nodeId: params.nodeId,
    sessionId: params.sessionId,
    mode: params.mode,
    ...(params.expectedTurnId ? { expectedTurnId: params.expectedTurnId } : {}),
    text: params.text,
    attachments: frozenAttachments,
    ...(frozenSecretFileIds ? { secretFileIds: frozenSecretFileIds } : {}),
    fromDraft: params.fromDraft,
    ...(params.dialogRequestId ? { dialogRequestId: params.dialogRequestId } : {}),
    requestSeq: params.requestSeq,
    ...(params.draftEditSeq !== undefined
      ? { draftEditSeq: params.draftEditSeq }
      : {}),
    ...(params.stopEpoch !== undefined ? { stopEpoch: params.stopEpoch } : {}),
  });
}

export function matchesSubmissionContent(
  pending: PendingSubmission,
  text: string,
  attachments: readonly AttachmentRef[],
  secretFileIds: readonly string[] = [],
): boolean {
  const pendingSecrets = pending.secretFileIds ?? [];
  return (
    pending.text === text &&
    pending.attachments.length === attachments.length &&
    pending.attachments.every((att, idx) => att.id === attachments[idx]?.id) &&
    pendingSecrets.length === secretFileIds.length &&
    pendingSecrets.every((id, idx) => id === secretFileIds[idx])
  );
}

/**
 * Determines whether the draft can be safely cleared after a submission is
 * confirmed. Any user edit after submit (even if it results in identical text)
 * or a Stop request during submit preserves the draft.
 */
export function shouldClearDraftAfterConfirm(
  submission: PendingSubmission,
  latest: {
    readonly text: string;
    readonly selectedSecretFileIds?: readonly string[];
    readonly draftEditSeq: number;
    readonly stopEpoch: number;
  },
  acceptedAttachments: readonly AttachmentRef[],
  hasIncompleteUploads: boolean,
): boolean {
  if (!submission.fromDraft || hasIncompleteUploads) return false;
  if (
    submission.stopEpoch !== undefined &&
    latest.stopEpoch !== submission.stopEpoch
  ) {
    return false;
  }
  if (
    submission.draftEditSeq !== undefined &&
    latest.draftEditSeq !== submission.draftEditSeq
  ) {
    return false;
  }
  return matchesSubmissionContent(
    submission,
    latest.text,
    acceptedAttachments,
    latest.selectedSecretFileIds ?? [],
  );
}

export function matchesPendingSubmission(
  pending: PendingSubmission,
  mode: InputMode,
  text: string,
  attachments: readonly AttachmentRef[],
  expectedTurnId?: string,
  secretFileIds: readonly string[] = [],
): boolean {
  return (
    pending.mode === mode &&
    (pending.expectedTurnId ?? undefined) === expectedTurnId &&
    matchesSubmissionContent(pending, text, attachments, secretFileIds)
  );
}

/**
 * Dispatches a frozen submission to the exact target endpoint.
 * Guarded steer always uses `/steer` with `expectedTurnId` and never falls back
 * to legacy unguarded `/input`.
 */
export async function dispatchSessionSubmission(
  api: ZavodApi,
  submission: PendingSubmission,
): Promise<ValidatedSubmitInputResponse> {
  const attachments =
    submission.attachments.length > 0
      ? submission.attachments.map((att) => ({ ...att }))
      : undefined;
  const secretFileIds =
    submission.secretFileIds && submission.secretFileIds.length > 0
      ? [...submission.secretFileIds]
      : undefined;

  if (submission.mode === "steer") {
    if (!submission.expectedTurnId) {
      throw new ApiError(
        400,
        "bad_request",
        "Для уточнения требуется подтверждённый активный ход",
      );
    }
    return api.steerSession(
      submission.nodeId,
      submission.sessionId,
      submission.commandId,
      {
        expectedTurnId: submission.expectedTurnId,
        text: submission.text,
        ...(attachments ? { attachments } : {}),
        ...(secretFileIds ? { secretFileIds } : {}),
      },
    );
  }

  return api.submitInput(
    submission.nodeId,
    submission.sessionId,
    submission.commandId,
    {
      mode: submission.mode,
      text: submission.text,
      ...(attachments ? { attachments } : {}),
      ...(secretFileIds ? { secretFileIds } : {}),
    },
  );
}

/**
 * Interprets HTTP 200 acceptance responses honestly: `not_sent`, `accepted: false`,
 * and owner-returned `uncertain` are never treated as confirmed success. Direct
 * inputs still in Phase 1 (`dispatching`) stay pending until Phase 2 settles.
 */
export function classifySubmissionResponse(
  res: ValidatedSubmitInputResponse,
  mode: InputMode = res.mode,
): SubmissionResponseOutcome {
  const deliveryAttemptId = res.deliveryAttemptId;
  if (!res.accepted || res.deliveryState === "not_sent") {
    return {
      kind: "not_sent",
      message: SUBMISSION_NOT_SENT_MESSAGE,
      ...(deliveryAttemptId ? { deliveryAttemptId } : {}),
    };
  }
  if (res.deliveryState === "uncertain") {
    return {
      kind: "owner_uncertain",
      message: SUBMISSION_OWNER_UNCERTAIN_MESSAGE,
      ...(deliveryAttemptId ? { deliveryAttemptId } : {}),
    };
  }
  if (mode !== "queue" && res.deliveryState === "dispatching") {
    return {
      kind: "dispatching",
      ...(deliveryAttemptId ? { deliveryAttemptId } : {}),
    };
  }
  return {
    kind: "accepted",
    ...(deliveryAttemptId ? { deliveryAttemptId } : {}),
  };
}

export function normalizeSubmissionError(err: unknown): NormalizedSubmitError {
  if (err instanceof ApiError) {
    if (err.code === "payload_too_large") {
      return {
        message: PAYLOAD_TOO_LARGE_INPUT_MESSAGE,
        code: err.code,
        isUncertain: false,
      };
    }
    if (err.code === "node_catalog_pending") {
      return {
        message: "Сведения о выбранной машине ещё не получены. Сообщение не отправлено.",
        code: err.code,
        isUncertain: false,
      };
    }
    if (err.code === "node_intake_unsupported") {
      return {
        message:
          err.message ||
          "Выбранная машина не поддерживает защищённый приём команд. Сообщение не отправлено.",
        code: err.code,
        isUncertain: false,
      };
    }
    if (err.isNodeOffline) {
      return {
        message: "Машина не в сети. Сообщение не отправлено.",
        code: err.code,
        isUncertain: false,
      };
    }
    if (isUncertainWriteError(err)) {
      return {
        message: "Ответ потерян до подтверждения. Повторите с тем же ключом.",
        code: err.code,
        isUncertain: true,
      };
    }
    if (isRestartRequiredError(err)) {
      return {
        message: RESTART_REQUIRED_ACTION_MESSAGE,
        code: err.code,
        isUncertain: false,
        restartRequired: true,
      };
    }
    if (err.isConflict) {
      const reason =
        err.details && typeof err.details.reason === "string"
          ? err.details.reason
          : null;
      if (reason === "idempotency_key_conflict") {
        return {
          message: "Этот ключ уже использован для другого сообщения.",
          code: err.code,
          isUncertain: false,
        };
      }
      if (reason === "session_busy") {
        return {
          message: "Сессия занята другим ходом. Поставьте сообщение в очередь.",
          code: err.code,
          isUncertain: false,
        };
      }
      return {
        message: "Ход изменился или уже завершился. Сообщение не отправлено.",
        code: err.code,
        isUncertain: false,
      };
    }
    if (err.isForbidden) {
      return {
        message: "Операция отклонена проверкой прав на машине.",
        code: err.code,
        isUncertain: false,
      };
    }
    if (err.code === "unauthorized") {
      return {
        message: "Нужна авторизация.",
        code: err.code,
        isUncertain: false,
      };
    }
    if (err.isNotFound) {
      if (err.message.includes("secret_file_unavailable") || err.message.includes("secret file")) {
        return {
          message: "Выбранный секретный файл удалён или истёк. Обновите выбор перед отправкой.",
          code: err.code,
          isUncertain: false,
        };
      }
      return {
        message: "Сессия не найдена.",
        code: err.code,
        isUncertain: false,
      };
    }
    return {
      message: err.message || "Не удалось отправить сообщение.",
      code: err.code,
      isUncertain: false,
    };
  }
  return {
    message: "Связь оборвалась до ответа. Повторите с тем же ключом.",
    code: "network_error",
    isUncertain: true,
  };
}

type TerminalDeliveryState = "delivered" | "not_sent" | "uncertain";
type IndexedDirectMessageState = Schemas["DeliveryState"] | "legacy_confirmed";

function isTerminalDeliveryState(
  state: Schemas["DeliveryState"] | IndexedDirectMessageState | undefined,
): state is TerminalDeliveryState {
  return state === "delivered" || state === "not_sent" || state === "uncertain";
}

export interface HistoryCommandIndex {
  readonly queuedCommandIds: ReadonlySet<string>;
  readonly attemptIdByCommandId: ReadonlyMap<string, string>;
  readonly directMessageStateByCommandId: ReadonlyMap<string, IndexedDirectMessageState>;
  readonly attemptStateByAttemptId: ReadonlyMap<string, Schemas["DeliveryState"]>;
}

/**
 * Indexes authoritative queue admissions and two-phase direct delivery states
 * for a single session in one pass over queue and stream events.
 */
export function indexSessionHistoryCommands(
  sessionId: string,
  queue: readonly QueuedMessage[],
  events: readonly StreamEvent[],
): HistoryCommandIndex {
  const queuedCommandIds = new Set<string>();
  const attemptIdByCommandId = new Map<string, string>();
  const directMessageStateByCommandId = new Map<string, IndexedDirectMessageState>();
  const attemptStateByAttemptId = new Map<string, Schemas["DeliveryState"]>();

  for (const item of queue) {
    if (item.sessionId !== sessionId) continue;
    if (item.intakeCommandId) {
      queuedCommandIds.add(item.intakeCommandId);
    }
  }

  for (const ev of events) {
    if (ev.sessionId !== sessionId) continue;
    const payload = ev.payload;
    if (payload.kind === "message" && payload.role === "user") {
      if (payload.commandId && payload.deliveryAttemptId) {
        attemptIdByCommandId.set(payload.commandId, payload.deliveryAttemptId);
      }
      if (payload.deliveryAttemptId && payload.deliveryState) {
        const prev = attemptStateByAttemptId.get(payload.deliveryAttemptId);
        if (!prev || prev === "dispatching" || isTerminalDeliveryState(payload.deliveryState)) {
          attemptStateByAttemptId.set(payload.deliveryAttemptId, payload.deliveryState);
        }
      }
      if (payload.commandId) {
        const nextState: IndexedDirectMessageState =
          payload.deliveryState ?? (payload.deliveryAttemptId ? "dispatching" : "legacy_confirmed");
        const prev = directMessageStateByCommandId.get(payload.commandId);
        if (
          !prev ||
          prev === "dispatching" ||
          nextState === "legacy_confirmed" ||
          isTerminalDeliveryState(nextState)
        ) {
          directMessageStateByCommandId.set(payload.commandId, nextState);
        }
      }
    } else if (payload.kind === "queue") {
      if (payload.message?.intakeCommandId) {
        queuedCommandIds.add(payload.message.intakeCommandId);
      }
    } else if (payload.kind === "turn") {
      if (payload.deliveryAttemptId && payload.deliveryState) {
        const prev = attemptStateByAttemptId.get(payload.deliveryAttemptId);
        if (!prev || prev === "dispatching" || isTerminalDeliveryState(payload.deliveryState)) {
          attemptStateByAttemptId.set(payload.deliveryAttemptId, payload.deliveryState);
        }
      }
    }
  }

  return {
    queuedCommandIds,
    attemptIdByCommandId,
    directMessageStateByCommandId,
    attemptStateByAttemptId,
  };
}

/**
 * Resolves the authoritative delivery outcome for a pending submission from
 * indexed session history using the exact same outcome shape as HTTP responses.
 */
export function resolveHistorySubmissionOutcome(
  index: HistoryCommandIndex,
  pending: Pick<PendingSubmission, "commandId" | "mode">,
  deliveryAttemptId: string | null | undefined,
): SubmissionResponseOutcome | null {
  if (pending.mode === "queue") {
    return index.queuedCommandIds.has(pending.commandId) ? { kind: "accepted" } : null;
  }

  const resolvedAttemptId =
    deliveryAttemptId ?? index.attemptIdByCommandId.get(pending.commandId) ?? undefined;
  const attemptState = resolvedAttemptId
    ? index.attemptStateByAttemptId.get(resolvedAttemptId)
    : undefined;
  const messageState = index.directMessageStateByCommandId.get(pending.commandId);

  let effectiveState: Schemas["DeliveryState"] | null = null;
  if (isTerminalDeliveryState(attemptState)) {
    effectiveState = attemptState;
  } else if (messageState === "legacy_confirmed") {
    effectiveState = "delivered";
  } else if (isTerminalDeliveryState(messageState)) {
    effectiveState = messageState;
  } else if (attemptState === "dispatching" || messageState === "dispatching") {
    effectiveState = "dispatching";
  }

  if (effectiveState === null) return null;
  if (effectiveState === "dispatching") {
    return {
      kind: "dispatching",
      ...(resolvedAttemptId ? { deliveryAttemptId: resolvedAttemptId } : {}),
    };
  }
  if (effectiveState === "delivered") {
    return {
      kind: "accepted",
      ...(resolvedAttemptId ? { deliveryAttemptId: resolvedAttemptId } : {}),
    };
  }
  if (effectiveState === "not_sent") {
    return {
      kind: "not_sent",
      message: SUBMISSION_NOT_SENT_MESSAGE,
      ...(resolvedAttemptId ? { deliveryAttemptId: resolvedAttemptId } : {}),
    };
  }
  return {
    kind: "owner_uncertain",
    message: SUBMISSION_OWNER_UNCERTAIN_MESSAGE,
    ...(resolvedAttemptId ? { deliveryAttemptId: resolvedAttemptId } : {}),
  };
}
