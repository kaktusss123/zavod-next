import type { Dialog, Schemas, StreamEvent } from "../gen/client.js";
import { ApiError, type ApiErrorCode } from "./api.js";
import {
  classifyDialog,
  extractUserInputQuestions,
  getOwnRecordValue,
  hasSecretUserInputQuestion,
  isUserInputSecretBlocked,
  resolveUserInputQuestionValue,
  type UserInputDraftValue,
  type UserInputQuestion,
} from "./dialogs.js";
import { isAgentQuestionElicitation } from "./mcp-elicitation.js";

export type DialogState = Schemas["DialogState"];
export type DialogAckMode = Schemas["DialogAckMode"];
export type RespondDialogResponse = Schemas["RespondDialogResponse"];

export type DialogDeliveryTone =
  | "neutral"
  | "online"
  | "running"
  | "warning"
  | "uncertain"
  | "danger";

export interface DialogDeliveryStatusView {
  readonly label: string;
  readonly tone: DialogDeliveryTone;
  readonly isProblem: boolean;
  readonly note?: string;
}

export interface DialogDeliveryStatusOptions {
  /** Current harness capability ceiling; never upgrades historical entries to protocol_acked. */
  readonly currentCapabilityMode?: DialogAckMode;
  /** Explicit ack mode recorded on the historical dialog itself, if available. */
  readonly recordedAckMode?: DialogAckMode;
}

export interface DialogEventEvidence {
  readonly latestState: DialogState;
  readonly latestCommandId?: string;
  readonly latestDeliveryAttemptId?: string;
  readonly seenCommandIds: ReadonlySet<string>;
  readonly seenDeliveryAttemptIds: ReadonlySet<string>;
  readonly latestSeq: number;
}

export interface QuestionAnswerLine {
  readonly id: string;
  readonly label: string;
  readonly question: string;
  readonly value: string | null;
  readonly isSecret: boolean;
}

export interface QuestionAdvanceGuard {
  readonly at: number;
  readonly fromRequestId: string;
  readonly x: number | null;
  readonly y: number | null;
}

export const QUESTION_ADVANCE_GUARD_MS = 400;
export const QUESTION_ADVANCE_GUARD_RADIUS_PX = 28;
export const SECRET_ANSWER_REDACTED_LABEL = "Скрытый ответ";
export const DIALOG_UNCERTAIN_STOP_HINT =
  "Если исполнитель заблокирован на ожидании ответа, обычное сообщение может не помочь — может понадобиться остановка процесса сессии.";

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

export function isAddressedQuestionDialog(dialog: Dialog): boolean {
  return classifyDialog(dialog) === "user_input" || isAgentQuestionElicitation(dialog);
}

export function canSubmitSingleClickOption(
  questions: readonly UserInputQuestion[],
): boolean {
  return (
    questions.length === 1 &&
    !questions[0].isSecret &&
    !questions[0].multiSelect &&
    questions[0].options.length > 0
  );
}

export function extractUserInputAnswerLines(
  dialog: Dialog,
  answerOverride?: Record<string, unknown>,
): readonly QuestionAnswerLine[] {
  const questions = extractUserInputQuestions(dialog);
  const dialogSecret = isUserInputSecretBlocked(dialog);
  const answerObj = answerOverride ?? dialog.answerJson;

  if (isAgentQuestionElicitation(dialog)) {
    const action = getOwnRecordValue(answerObj, "action");
    if (action === "cancel" || action === "decline") {
      return [
        {
          id: "__action__",
          label: "Решение",
          question: "Решение",
          value: action === "cancel" ? "Отменено" : "Отклонено",
          isSecret: false,
        },
      ];
    }
    const rawContent = getOwnRecordValue(answerObj, "content");
    const content = isRecord(rawContent) ? rawContent : undefined;
    return questions.map((q) => {
      const fieldName = q.elicitationFieldName ?? q.id;
      const rawVal = getOwnRecordValue(content, fieldName);
      const rawOther = q.otherFieldName
        ? getOwnRecordValue(content, q.otherFieldName)
        : undefined;
      const labelForWire = (wire: string): string => {
        const match = q.options.find((opt) => (opt.value ?? opt.label) === wire);
        return match ? match.label : wire;
      };
      const parts: string[] = [];
      if (typeof rawVal === "string" && rawVal.length > 0) {
        parts.push(labelForWire(rawVal));
      } else if (Array.isArray(rawVal)) {
        for (const item of rawVal) {
          if (typeof item === "string" && item.length > 0) {
            parts.push(labelForWire(item));
          }
        }
      }
      if (typeof rawOther === "string" && rawOther.trim().length > 0) {
        parts.push(rawOther);
      }
      const joined = parts.join(", ");
      return {
        id: q.id,
        label: q.header ?? q.question,
        question: q.question,
        value: joined.length > 0 ? joined : null,
        isSecret: false,
      };
    });
  }

  const rawAnswers = dialogSecret
    ? undefined
    : getOwnRecordValue(answerObj, "answers");
  const answersRecord = isRecord(rawAnswers) ? rawAnswers : undefined;

  return questions.map((q) => {
    const isSecret = dialogSecret || q.isSecret;
    if (isSecret) {
      return {
        id: q.id,
        label: q.header ?? q.question,
        question: q.question,
        value: null,
        isSecret: true,
      };
    }
    const entry = getOwnRecordValue(answersRecord, q.id);
    const rawValues = isRecord(entry) ? getOwnRecordValue(entry, "answers") : undefined;
    const joined = Array.isArray(rawValues)
      ? rawValues
          .filter((item): item is string => typeof item === "string" && item.length > 0)
          .join(", ")
      : "";
    return {
      id: q.id,
      label: q.header ?? q.question,
      question: q.question,
      value: joined.length > 0 ? joined : null,
      isSecret: false,
    };
  });
}

export function formatUserInputAnswerSummary(
  dialog: Dialog,
  answerOverride?: Record<string, unknown>,
): string {
  if (isUserInputSecretBlocked(dialog)) {
    return "";
  }
  const lines = extractUserInputAnswerLines(dialog, answerOverride).filter(
    (line) => !line.isSecret && line.value !== null,
  );
  if (lines.length === 0) return "";
  if (lines.length === 1) {
    return lines[0].value ?? "";
  }
  return lines.map((line) => `${line.label}: ${line.value}`).join("\n");
}

export function formatUserInputDraftSummary(
  questions: readonly UserInputQuestion[],
  draft: Record<string, UserInputDraftValue | undefined>,
): string {
  if (hasSecretUserInputQuestion(questions)) {
    return "";
  }
  const parts: string[] = [];
  for (const q of questions) {
    const val = resolveUserInputQuestionValue(q, getOwnRecordValue(draft, q.id));
    if (val.trim().length === 0) continue;
    parts.push(
      questions.length === 1 ? val : `${q.header ?? q.question}: ${val}`,
    );
  }
  return parts.join("\n");
}

export function indexDialogEvents(
  events: readonly StreamEvent[],
  sessionId: string,
): Record<string, DialogEventEvidence> {
  const index: Record<
    string,
    {
      latestState: DialogState;
      latestCommandId?: string;
      latestDeliveryAttemptId?: string;
      seenCommandIds: Set<string>;
      seenDeliveryAttemptIds: Set<string>;
      latestSeq: number;
    }
  > = Object.create(null);
  for (const ev of events) {
    if (ev.sessionId !== sessionId || ev.payload.kind !== "dialog") {
      continue;
    }
    const dialog = ev.payload.dialog;
    if (dialog.sessionId !== sessionId) {
      continue;
    }
    const prev = index[dialog.requestId];
    const seenCommandIds = prev ? prev.seenCommandIds : new Set<string>();
    const seenDeliveryAttemptIds = prev
      ? prev.seenDeliveryAttemptIds
      : new Set<string>();
    if (ev.payload.commandId) {
      seenCommandIds.add(ev.payload.commandId);
    }
    if (ev.payload.deliveryAttemptId) {
      seenDeliveryAttemptIds.add(ev.payload.deliveryAttemptId);
    }
    if (prev && ev.seq < prev.latestSeq) {
      continue;
    }
    index[dialog.requestId] = {
      latestState: dialog.state,
      ...(ev.payload.commandId ? { latestCommandId: ev.payload.commandId } : {}),
      ...(ev.payload.deliveryAttemptId
        ? { latestDeliveryAttemptId: ev.payload.deliveryAttemptId }
        : {}),
      seenCommandIds,
      seenDeliveryAttemptIds,
      latestSeq: ev.seq,
    };
  }
  return index;
}

export function formatDialogDeliveryStatus(
  state: DialogState,
  options?: DialogDeliveryStatusOptions,
): DialogDeliveryStatusView {
  switch (state) {
    case "answered":
      if (options?.recordedAckMode === "protocol_acked") {
        return {
          label: "Подтверждено исполнителем",
          tone: "online",
          isProblem: false,
        };
      }
      if (
        options?.recordedAckMode === "written_to_stdin" ||
        options?.currentCapabilityMode === "written_to_stdin"
      ) {
        return {
          label: "Записано в процесс",
          tone: "neutral",
          isProblem: false,
        };
      }
      return {
        label: "Ответ передан",
        tone: "neutral",
        isProblem: false,
        note: "Способ подтверждения не зафиксирован в истории",
      };
    case "answering":
      return {
        label: "Отправляется…",
        tone: "running",
        isProblem: false,
      };
    case "failed":
      return {
        label: "Не доставлено",
        tone: "danger",
        isProblem: true,
      };
    case "uncertain":
      return {
        label: "Исход не подтверждён",
        tone: "uncertain",
        isProblem: true,
      };
    case "cancelled":
      return {
        label: "Отменён",
        tone: "warning",
        isProblem: false,
      };
    case "expired":
      return {
        label: "Срок истёк",
        tone: "warning",
        isProblem: false,
      };
    case "pending":
      return {
        label: "Ожидает ответа",
        tone: "warning",
        isProblem: false,
      };
  }
}

export type DialogResponseOutcome =
  | { readonly kind: "resolved" }
  | { readonly kind: "dispatching" }
  | { readonly kind: "owner_uncertain"; readonly message: string }
  | { readonly kind: "failed"; readonly message: string }
  | { readonly kind: "closed"; readonly reason: string };

export function classifyDialogSubmitResponse(
  res: RespondDialogResponse,
): DialogResponseOutcome {
  if (res.state === "uncertain" || res.deliveryState === "uncertain") {
    return {
      kind: "owner_uncertain",
      message:
        "Неизвестно, получил ли исполнитель ответ. Автоматический повтор не выполняется.",
    };
  }
  if (res.state === "cancelled") {
    return {
      kind: "closed",
      reason: "Вопрос отменён.",
    };
  }
  if (res.state === "expired") {
    return {
      kind: "closed",
      reason: "Срок действия вопроса истёк.",
    };
  }
  if (res.state === "failed" || res.deliveryState === "not_sent") {
    return {
      kind: "failed",
      message: "Ответ не доставлен исполнителю. Проверьте вопрос и попробуйте снова.",
    };
  }
  if (res.state === "answering" || res.deliveryState === "dispatching") {
    return { kind: "dispatching" };
  }
  return { kind: "resolved" };
}

export interface NormalizedDialogError {
  readonly kind:
    | "network_uncertain"
    | "node_offline"
    | "conflict"
    | "closed"
    | "failed";
  readonly code: ApiErrorCode;
  readonly message: string;
  readonly isUncertain: boolean;
  readonly isIdempotencyConflict: boolean;
}

export function classifyDialogSubmitError(err: unknown): NormalizedDialogError {
  if (err instanceof ApiError) {
    if (err.isNodeOffline) {
      return {
        kind: "node_offline",
        code: err.code,
        message: "Машина не в сети. Ответ не отправлен.",
        isUncertain: false,
        isIdempotencyConflict: false,
      };
    }
    if (err.isUncertain) {
      return {
        kind: "network_uncertain",
        code: err.code,
        message:
          "Связь оборвалась до квитанции. Автоматический повтор не выполняется — можно повторить ответ тем же ключом (если прошлый запрос не дошёл, ответ отправится впервые).",
        isUncertain: true,
        isIdempotencyConflict: false,
      };
    }
    if (err.isConflict) {
      const reason =
        err.details && typeof err.details.reason === "string"
          ? err.details.reason
          : null;
      const isIdempotencyConflict = reason === "idempotency_key_conflict";
      return {
        kind: "conflict",
        code: err.code,
        message: isIdempotencyConflict
          ? "Ключ этой отправки уже использован для другого ответа."
          : "Вопрос уже закрыт или на него ответили в другом окне.",
        isUncertain: false,
        isIdempotencyConflict,
      };
    }
    if (err.isNotFound) {
      return {
        kind: "closed",
        code: err.code,
        message: "Вопрос больше не найден в сессии.",
        isUncertain: false,
        isIdempotencyConflict: false,
      };
    }
    if (err.isForbidden) {
      return {
        kind: "failed",
        code: err.code,
        message: "Операция отклонена проверкой прав на машине.",
        isUncertain: false,
        isIdempotencyConflict: false,
      };
    }
    if (err.code === "unauthorized") {
      return {
        kind: "failed",
        code: err.code,
        message: "Нужна авторизация.",
        isUncertain: false,
        isIdempotencyConflict: false,
      };
    }
    return {
      kind: "failed",
      code: err.code,
      message: err.message || "Не удалось отправить ответ.",
      isUncertain: false,
      isIdempotencyConflict: false,
    };
  }
  return {
    kind: "network_uncertain",
    code: "network_error",
    message:
      "Связь оборвалась до квитанции. Автоматический повтор не выполняется — можно повторить ответ тем же ключом (если прошлый запрос не дошёл, ответ отправится впервые).",
    isUncertain: true,
    isIdempotencyConflict: false,
  };
}

/**
 * Guards a newly revealed question in a series against accidental carry-over:
 * browser-recognized multi-click continuations (`detail >= 2`) are blocked
 * regardless of elapsed time or coordinates, while `detail === 1` repeat taps
 * are blocked within the short time/radius window. Accessible activations
 * (`detail <= 0`) are not blocked.
 */
export function shouldGuardQuestionClick(
  lastAdvance: QuestionAdvanceGuard | null,
  currentRequestId: string,
  coords: { readonly x: number | null; readonly y: number | null },
  now: number,
  detail: number,
): boolean {
  if (!lastAdvance || lastAdvance.fromRequestId === currentRequestId) {
    return false;
  }
  if (detail >= 2) {
    return true;
  }
  if (detail <= 0) {
    return false;
  }
  const elapsed = now - lastAdvance.at;
  if (elapsed < 0 || elapsed > QUESTION_ADVANCE_GUARD_MS) {
    return false;
  }
  if (
    lastAdvance.x !== null &&
    lastAdvance.y !== null &&
    coords.x !== null &&
    coords.y !== null
  ) {
    const dx = coords.x - lastAdvance.x;
    const dy = coords.y - lastAdvance.y;
    return Math.hypot(dx, dy) <= QUESTION_ADVANCE_GUARD_RADIUS_PX;
  }
  return false;
}
