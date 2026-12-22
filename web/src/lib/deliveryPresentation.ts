import {
  projectInlineMessageDelivery,
  type XRayDeliveryProjection,
} from "./deliveryProjection.js";
import type { TurnStatus, XRayMessage } from "./xray.js";

export const RESTART_PROCESS_HINT =
  "Если процесс с тех пор не перезапускали, перезапустите его перед новой отправкой.";
export const NO_AUTO_RETRY_NOTE = "Автоматический повтор не выполняется.";

// Session previews on older nodes carry only the sanitized text, without a code.
export function piFailureLabel(message?: string): string | undefined {
  if (message === "Pi reported a failed turn") return "Не удалось получить ответ модели";
}
const UNCERTAIN_RECEIPT_NOTE = "Квитанция отправки была неопределённой.";
const ACK_NOT_APPLIED_NOTE = "Применение сообщения этим не доказано.";
const CHECK_HISTORY_BEFORE_RETRY_NOTE =
  "Проверьте историю чата перед повторной отправкой.";
const CONFLICTING_DELIVERY_NOTE =
  "Сведения о доставке противоречат друг другу.";

export type DeliveryNoticeTone =
  | "neutral"
  | "running"
  | "warning"
  | "uncertain"
  | "danger";

export type UserBubbleVariant =
  | "normal"
  | "pending_steer"
  | "warning"
  | "uncertain"
  | "danger";

export interface UserMessageDeliveryView {
  readonly showNotice: boolean;
  readonly boxed: boolean;
  readonly isPendingSteer: boolean;
  readonly bubbleVariant: UserBubbleVariant;
  readonly tone: DeliveryNoticeTone;
  readonly role: "status" | "alert";
  readonly headline: string | null;
  readonly details: readonly string[];
}

const CLEAN_VIEW: UserMessageDeliveryView = {
  showNotice: false,
  boxed: false,
  isPendingSteer: false,
  bubbleVariant: "normal",
  tone: "neutral",
  role: "status",
  headline: null,
  details: [],
};

// Map lookup prevents Object.prototype keys from being treated as known reasons.
const SAFE_REASON_TEXT = new Map<string, string>([
  ["agy_prompt_waiting_dialog", "Исполнитель ждёт ответа на вопрос или разрешения."],
  ["agy_prompt_cancelled", "Выполнение хода было прервано."],
  ["transport_closed", "Соединение с процессом исполнителя закрылось."],
  ["launch_superseded", "Запуск отменили новой командой."],
  ["launch_unavailable", "Не удалось запустить исполнителя."],
  ["process_restarted", "Процесс был перезапущен."],
  ["process_exited", "Процесс завершился."],
  ["attachment_verification_failed", "Не прошла проверка вложения."],
  ["payload_too_large", "Сообщение слишком большое."],
  ["node_offline", "Машина не в сети."],
  ["peer_outcome_uncertain", "Связь с машиной оборвалась до ответа."],
  ["turn_ended", "Ход уже завершился."],
  ["turn_not_active", "Ход уже не идёт."],
  ["no_active_turn", "Нет активного хода."],
  ["steer_unsupported", "Уточнение во время хода недоступно."],
  ["conflict", "Состояние сессии изменилось."],
  ["forbidden", "Недостаточно прав для операции."],
  ["unauthorized", "Нужна авторизация."],
]);

function makeView(
  overrides: Partial<UserMessageDeliveryView>,
): UserMessageDeliveryView {
  return { ...CLEAN_VIEW, ...overrides };
}

function isTerminalTurnStatus(status?: TurnStatus): boolean {
  return (
    status === "completed" ||
    status === "failed" ||
    status === "interrupted" ||
    status === "uncertain"
  );
}

export function hasDeliveryIssueNotice(view: UserMessageDeliveryView): boolean {
  return Boolean(
    view.showNotice &&
      view.headline &&
      (view.tone === "danger" ||
        view.tone === "uncertain" ||
        view.tone === "warning"),
  );
}

const SHORT_RU_MONTHS = [
  "янв",
  "фев",
  "мар",
  "апр",
  "мая",
  "июн",
  "июл",
  "авг",
  "сен",
  "окт",
  "ноя",
  "дек",
] as const;

function isSameLocalCalendarDay(a: Date, b: Date): boolean {
  return (
    a.getFullYear() === b.getFullYear() &&
    a.getMonth() === b.getMonth() &&
    a.getDate() === b.getDate()
  );
}

export type MessageTimeFormat = "relative" | "exact" | "hidden";

export function formatMessageTime(
  isoTimestamp?: string,
  nowMs: number = Date.now(),
  format: MessageTimeFormat = "relative",
): string | null {
  if (format === "hidden" || !isoTimestamp) return null;
  const parsed = new Date(isoTimestamp);
  if (Number.isNaN(parsed.getTime())) return null;

  const hours = String(parsed.getHours()).padStart(2, "0");
  const minutes = String(parsed.getMinutes()).padStart(2, "0");
  const timePart = `${hours}:${minutes}`;

  if (format === "exact") {
    const day = String(parsed.getDate()).padStart(2, "0");
    const month = String(parsed.getMonth() + 1).padStart(2, "0");
    return `${day}.${month}.${parsed.getFullYear()}, ${timePart}`;
  }

  const now = new Date(nowMs);
  if (Number.isNaN(now.getTime()) || isSameLocalCalendarDay(parsed, now)) {
    return timePart;
  }

  const yesterday = new Date(
    now.getFullYear(),
    now.getMonth(),
    now.getDate() - 1,
  );
  if (isSameLocalCalendarDay(parsed, yesterday)) {
    return `вчера, ${timePart}`;
  }

  const day = parsed.getDate();
  const month = SHORT_RU_MONTHS[parsed.getMonth()];
  if (parsed.getFullYear() === now.getFullYear()) {
    return `${day} ${month}, ${timePart}`;
  }
  return `${day} ${month} ${parsed.getFullYear()}, ${timePart}`;
}

export function formatSafeDeliveryReason(errorCode: string): string | null {
  return SAFE_REASON_TEXT.get(errorCode.trim()) ?? null;
}

const SAFE_RPC_ERROR_CODE_RE = /^rpc_error_-?\d{1,6}$/;

function formatSafeRpcRejectCode(errorCode: string): string | null {
  const trimmed = errorCode.trim();
  return SAFE_RPC_ERROR_CODE_RE.test(trimmed) ? `Код отказа: ${trimmed}` : null;
}

function collectSafeReasons(errorCodes: readonly string[]): string[] {
  const lines: string[] = [];
  for (const code of errorCodes) {
    const text = formatSafeDeliveryReason(code);
    if (text && !lines.includes(text)) {
      lines.push(text);
    }
  }
  return lines;
}

function pushUnique(target: string[], line: string): void {
  if (!target.includes(line)) {
    target.push(line);
  }
}

function resolveProblemView(
  delivery: XRayDeliveryProjection,
): UserMessageDeliveryView {
  const details: string[] = [];
  if (delivery.restartRequired) {
    pushUnique(details, RESTART_PROCESS_HINT);
  }
  const safeReasons = collectSafeReasons(delivery.errorCodes);
  for (const reason of safeReasons) {
    pushUnique(details, reason);
  }
  if (delivery.outcome === "rejected" && safeReasons.length === 0) {
    for (const code of delivery.rejectedErrorCodes ?? []) {
      const rpcCode = formatSafeRpcRejectCode(code);
      if (rpcCode) {
        pushUnique(details, rpcCode);
        break;
      }
    }
  }

  const hasCompleted = delivery.evidence.includes("completed");
  const hasRegistered = delivery.evidence.includes("registered");
  const hasAcknowledged = delivery.evidence.includes("acknowledged");
  const hasLeftPending = delivery.evidence.includes("left_pending");
  const hasWritten = delivery.evidence.includes("written");

  let headline: string;
  let tone: DeliveryNoticeTone = "danger";
  let bubbleVariant: UserBubbleVariant = "danger";
  let uncertainHeadlineOnly = false;

  switch (delivery.outcome) {
    case "not_sent":
      headline = "Сообщение не принято";
      break;
    case "rejected":
      headline = "Исполнитель отклонил сообщение";
      break;
    case "failed":
      headline = "Не удалось обработать сообщение";
      break;
    case "left_pending":
      headline = "Уточнение осталось во внутренней очереди исполнителя";
      tone = "warning";
      bubbleVariant = "warning";
      break;
    case "uncertain":
      tone = "uncertain";
      bubbleVariant = "uncertain";
      if (hasCompleted) {
        headline = delivery.lateEvidence.includes("completed")
          ? "Позже пришло подтверждение: сообщение обработано"
          : "Обработка сообщения завершилась";
      } else if (hasRegistered) {
        headline = delivery.lateEvidence.includes("registered")
          ? "Позже исполнитель принял сообщение в ход"
          : "Исполнитель принял сообщение в ход";
      } else if (hasAcknowledged) {
        headline = delivery.lateEvidence.includes("acknowledged")
          ? "Позже исполнитель подтвердил получение сообщения"
          : "Исполнитель подтвердил получение сообщения";
        pushUnique(details, ACK_NOT_APPLIED_NOTE);
      } else {
        uncertainHeadlineOnly = true;
        headline = delivery.ownerUncertain
          ? "Неизвестно, дошло ли сообщение"
          : "Неизвестно, обработано ли сообщение";
      }
      pushUnique(details, CHECK_HISTORY_BEFORE_RETRY_NOTE);
      break;
    default:
      headline = "Противоречивые сведения о доставке";
      tone = "uncertain";
      bubbleVariant = "uncertain";
      pushUnique(details, CHECK_HISTORY_BEFORE_RETRY_NOTE);
      break;
  }

  if (delivery.ownerUncertain && !uncertainHeadlineOnly) {
    pushUnique(details, UNCERTAIN_RECEIPT_NOTE);
  }

  if (delivery.hasConflict) {
    if (delivery.outcome !== "uncertain") {
      if (hasCompleted) {
        pushUnique(details, "При этом обработка сообщения завершилась.");
      } else if (hasRegistered) {
        pushUnique(details, "При этом исполнитель принял сообщение в ход.");
      } else if (hasAcknowledged) {
        pushUnique(details, "При этом исполнитель подтвердил получение сообщения.");
        pushUnique(details, ACK_NOT_APPLIED_NOTE);
      }
      if (delivery.outcome !== "left_pending" && hasLeftPending) {
        pushUnique(
          details,
          "При этом уточнение отмечено как оставшееся во внутренней очереди исполнителя.",
        );
      }
      if (delivery.outcome === "not_sent" && hasWritten) {
        pushUnique(details, "При этом отмечена запись сообщения в процесс.");
      }
    }
    pushUnique(details, CONFLICTING_DELIVERY_NOTE);
  }

  pushUnique(details, NO_AUTO_RETRY_NOTE);

  return makeView({
    showNotice: true,
    boxed: true,
    bubbleVariant,
    tone,
    role: "alert",
    headline,
    details,
  });
}

export interface UserMessageDeliveryViewOptions {
  readonly turnHasAgentActivity?: boolean;
}

export function resolveUserMessageDeliveryView(
  message: Pick<XRayMessage, "delivery" | "deliveryState" | "inputMode">,
  turnStatus?: TurnStatus,
  options?: UserMessageDeliveryViewOptions,
): UserMessageDeliveryView {
  const turnEnded = isTerminalTurnStatus(turnStatus);
  const delivery =
    message.delivery ??
    (message.deliveryState
      ? projectInlineMessageDelivery(message, 0)
      : undefined);

  if (!delivery) {
    return CLEAN_VIEW;
  }

  const turnConfirmedPrimary =
    Boolean(options?.turnHasAgentActivity) &&
    delivery.inputMode !== "steer" &&
    message.inputMode !== "steer";

  if (delivery.isProblem) {
    if (
      turnConfirmedPrimary &&
      delivery.outcome === "uncertain" &&
      !delivery.hasConflict &&
      !delivery.restartRequired
    ) {
      return CLEAN_VIEW;
    }
    return resolveProblemView(delivery);
  }

  if (delivery.inputMode === "steer") {
    if (delivery.firstRegisteredSeq !== undefined) {
      return CLEAN_VIEW;
    }
    if (!turnEnded) {
      return makeView({
        showNotice: false,
        isPendingSteer: true,
        bubbleVariant: "pending_steer",
        headline: "Ожидает подтверждения",
      });
    }
    if (delivery.outcome === "dispatching") {
      return makeView({
        showNotice: true,
        boxed: true,
        tone: "warning",
        headline: "Передача уточнения не подтверждена",
        details: [NO_AUTO_RETRY_NOTE],
      });
    }
    if (turnStatus === "completed") {
      return CLEAN_VIEW;
    }
    return makeView({
      showNotice: true,
      boxed: false,
      tone: "neutral",
      headline: "Уточнение передано, но место в ходе неизвестно",
    });
  }

  if (
    delivery.receiptState === "delivered" ||
    delivery.outcome === "delivered" ||
    delivery.outcome === "acknowledged" ||
    delivery.outcome === "registered" ||
    delivery.outcome === "completed"
  ) {
    return CLEAN_VIEW;
  }

  if (turnConfirmedPrimary) {
    return CLEAN_VIEW;
  }

  if (turnEnded) {
    return makeView({
      showNotice: true,
      boxed: true,
      tone: "warning",
      headline: "Передача не подтверждена",
      details:
        delivery.outcome === "dispatching"
          ? [CHECK_HISTORY_BEFORE_RETRY_NOTE, NO_AUTO_RETRY_NOTE]
          : [NO_AUTO_RETRY_NOTE],
    });
  }

  return makeView({
    showNotice: false,
    bubbleVariant: "pending_steer",
    headline: "Ожидает подтверждения",
  });
}
