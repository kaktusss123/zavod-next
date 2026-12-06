import type { XRayDeliveryProjection } from "./deliveryProjection.js";
import type { TurnStatus, XRayMessage } from "./xray.js";

export const RESTART_PROCESS_HINT =
  "Если процесс с тех пор не перезапускали, перезапустите его перед новой отправкой.";
export const NO_AUTO_RETRY_NOTE = "Автоматический повтор не выполняется.";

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
  ["launch_superseded", "Запуск отменили новой командой."],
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

export function formatMessageTime(isoTimestamp?: string): string | null {
  if (!isoTimestamp) return null;
  const parsed = new Date(isoTimestamp);
  if (Number.isNaN(parsed.getTime())) return null;
  const hours = String(parsed.getHours()).padStart(2, "0");
  const minutes = String(parsed.getMinutes()).padStart(2, "0");
  return `${hours}:${minutes}`;
}

export function formatSafeDeliveryReason(errorCode: string): string | null {
  return SAFE_REASON_TEXT.get(errorCode.trim()) ?? null;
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
  for (const reason of collectSafeReasons(delivery.errorCodes)) {
    pushUnique(details, reason);
  }
  if (delivery.lateEvidence.length > 0) {
    pushUnique(
      details,
      delivery.lateEvidence.includes("registered")
        ? "Позже в журнале отмечена регистрация в ходе."
        : "Позже пришли новые отметки о доставке.",
    );
  }
  if (delivery.hasConflict) {
    pushUnique(details, "Сведения о доставке противоречат друг другу.");
  }

  let headline: string;
  let tone: DeliveryNoticeTone = "danger";
  let bubbleVariant: UserBubbleVariant = "danger";

  switch (delivery.outcome) {
    case "not_sent":
      headline = "Сообщение не отправлено";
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
      headline = delivery.ownerUncertain
        ? "Неизвестно, дошло ли сообщение"
        : "Неизвестно, обработано ли сообщение";
      tone = "uncertain";
      bubbleVariant = "uncertain";
      pushUnique(details, "Проверьте журнал перед повторной отправкой.");
      break;
    default:
      headline = "Противоречивые сведения о доставке";
      tone = "uncertain";
      bubbleVariant = "uncertain";
      pushUnique(details, "Проверьте журнал перед повторной отправкой.");
      break;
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

export function resolveUserMessageDeliveryView(
  message: Pick<XRayMessage, "delivery" | "deliveryState" | "inputMode">,
  turnStatus?: TurnStatus,
): UserMessageDeliveryView {
  const turnEnded = isTerminalTurnStatus(turnStatus);
  const delivery = message.delivery;

  if (!delivery) {
    if (!message.deliveryState || message.deliveryState === "delivered") {
      return CLEAN_VIEW;
    }
    if (message.deliveryState === "not_sent") {
      return makeView({
        showNotice: true,
        boxed: true,
        bubbleVariant: "danger",
        tone: "danger",
        role: "alert",
        headline: "Сообщение не отправлено",
        details: [NO_AUTO_RETRY_NOTE],
      });
    }
    if (message.deliveryState === "uncertain") {
      return makeView({
        showNotice: true,
        boxed: true,
        bubbleVariant: "uncertain",
        tone: "uncertain",
        role: "alert",
        headline: "Неизвестно, дошло ли сообщение",
        details: ["Проверьте журнал перед повторной отправкой.", NO_AUTO_RETRY_NOTE],
      });
    }
    if (turnEnded) {
      return makeView({
        showNotice: true,
        boxed: true,
        tone: "warning",
        headline: "Передача не подтверждена",
        details: [NO_AUTO_RETRY_NOTE],
      });
    }
    const isSteer = message.inputMode === "steer";
    return makeView({
      showNotice: true,
      isPendingSteer: isSteer,
      bubbleVariant: isSteer ? "pending_steer" : "normal",
      tone: isSteer ? "neutral" : "running",
      headline: isSteer ? "Уточнение отправляется..." : "Отправляется...",
    });
  }

  if (delivery.isProblem) {
    return resolveProblemView(delivery);
  }

  if (delivery.inputMode === "steer") {
    if (delivery.firstRegisteredSeq !== undefined) {
      return makeView({
        showNotice: true,
        headline: "Уточнение зарегистрировано в ходе",
      });
    }
    if (!turnEnded) {
      return makeView({
        showNotice: true,
        isPendingSteer: true,
        bubbleVariant: "pending_steer",
        headline:
          delivery.outcome === "dispatching"
            ? "Уточнение отправляется..."
            : "Уточнение ждёт места в ходе",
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
    return makeView({
      showNotice: true,
      boxed: true,
      tone: "warning",
      headline: "Уточнение передано, но место в ходе неизвестно",
    });
  }

  if (
    delivery.outcome === "delivered" ||
    delivery.outcome === "acknowledged" ||
    delivery.outcome === "registered" ||
    delivery.outcome === "completed"
  ) {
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
          ? ["Проверьте журнал перед повторной отправкой.", NO_AUTO_RETRY_NOTE]
          : [NO_AUTO_RETRY_NOTE],
    });
  }

  return makeView({
    showNotice: true,
    tone: "running",
    headline: "Отправляется...",
  });
}
