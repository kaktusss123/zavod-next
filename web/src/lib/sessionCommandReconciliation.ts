import type { NodeInfo, QueuedMessage, Schemas, StreamEvent } from "../gen/client.js";
import {
  ApiError,
  supportsFirstSendRecovery,
  type ZavodApi,
} from "./api.js";
import type {
  InputCommandRecoveryRecord,
  SessionCommandRecoveryStatus,
} from "./sessionCommandRecoveryStorage.js";
import {
  normalizeSubmissionError,
  type InputMode,
} from "./sessionSubmission.js";

export type RecoveredInputStatus =
  | "uncertain"
  | "awaiting_sync"
  | "owner_uncertain"
  | "not_found_receipt"
  | "not_sent";

export interface RecoveredInputCommand {
  readonly commandId: string;
  readonly nodeId: string;
  readonly sessionId: string;
  readonly mode: InputMode;
  readonly expectedTurnId?: string;
  readonly dialogRequestId?: string;
  readonly deliveryAttemptId: string | null;
  readonly status: RecoveredInputStatus;
  readonly reconciling: boolean;
  readonly message: string;
  readonly legacyLimited: boolean;
}

export interface HistoryCommandIndex {
  readonly commandIds: ReadonlySet<string>;
  readonly attemptIds: ReadonlySet<string>;
}

const MODE_GENITIVE_LABELS: Readonly<Record<InputMode, string>> = {
  send: "отправки сообщения",
  queue: "постановки в очередь",
  steer: "уточнения активного хода",
};

export const INPUT_LEGACY_RECOVERY_NOTE =
  "Эта версия машины не поддерживает проверку квитанции по ключу. История сессии перезапрошена — проверьте ленту и очередь вручную перед новой отправкой.";

export const INPUT_RECEIPT_AWAITING_SYNC_NOTE =
  "Квитанция подтверждает приём — ждём обновления истории сессии по этому адресу…";

export const INPUT_RECEIPT_OWNER_UNCERTAIN_NOTE =
  "Владелец сообщил о неизвестном исходе команды. Автоматический повтор не выполняется — сверьте журнал перед новой отправкой.";

export const INPUT_RECEIPT_NOT_SENT_NOTE =
  "По квитанции сообщение не принято. Проверьте ленту и при необходимости отправьте сообщение заново.";

export const INPUT_RECEIPT_NOT_FOUND_NOTE =
  "Квитанция не найдена в журнале узла. Отсутствие квитанции не гарантирует, что команда не применилась — сверьте историю перед новой отправкой.";

export const QUEUE_PENDING_RECONCILE_NOTE =
  "История и очередь сессии перезапрошены. Проверьте очередь или явно повторите постановку тем же ключом.";

export const QUEUE_RECOVERED_RECONCILE_NOTE =
  "История и очередь сессии перезапрошены. Сверьте очередь и ленту по этой сессии перед новой отправкой.";

/**
 * `/input-receipts/{commandId}` applies ONLY to direct `send` and `steer`
 * (including atomic queue-to-steer promotions). Queue intake reconciles solely
 * via addressed session history and queue `intakeCommandId`.
 */
export function supportsDirectInputReceipt(mode: InputMode): boolean {
  return mode === "send" || mode === "steer";
}

export function buildInputRecoveryRecord(params: {
  readonly mode: InputMode;
  readonly nodeId: string;
  readonly sessionId: string;
  readonly commandId: string;
  readonly expectedTurnId?: string;
  readonly dialogRequestId?: string;
  readonly status: SessionCommandRecoveryStatus;
  readonly deliveryAttemptId?: string | null;
}): InputCommandRecoveryRecord {
  return {
    version: 1,
    kind: params.mode,
    nodeId: params.nodeId,
    sessionId: params.sessionId,
    commandId: params.commandId,
    ...(params.mode === "steer" && params.expectedTurnId
      ? { expectedTurnId: params.expectedTurnId }
      : {}),
    ...(params.dialogRequestId
      ? { dialogRequestId: params.dialogRequestId }
      : {}),
    status: params.status,
    ...(params.deliveryAttemptId
      ? { deliveryAttemptId: params.deliveryAttemptId }
      : {}),
  };
}

export function buildRecoveredInputMessage(
  mode: InputMode,
  status: SessionCommandRecoveryStatus,
): string {
  const label = MODE_GENITIVE_LABELS[mode];
  switch (status) {
    case "awaiting_sync":
      return `После перезагрузки ждём подтверждения ${label} в истории сессии. Текст сообщения не сохранялся на диск.`;
    case "owner_uncertain":
      return `После перезагрузки остался неизвестный исход ${label} на стороне владельца. Автоматический повтор не выполняется — сверьте историю.`;
    default:
      return `После перезагрузки осталась неподтверждённая попытка ${label}. Текст не сохранялся на диск — сверьте историю перед новой отправкой.`;
  }
}

export function hydrateRecoveredInputCommand(
  record: InputCommandRecoveryRecord,
): RecoveredInputCommand {
  const status: RecoveredInputStatus =
    record.status === "awaiting_sync"
      ? "awaiting_sync"
      : record.status === "owner_uncertain"
        ? "owner_uncertain"
        : "uncertain";
  return {
    commandId: record.commandId,
    nodeId: record.nodeId,
    sessionId: record.sessionId,
    mode: record.kind,
    ...(record.expectedTurnId ? { expectedTurnId: record.expectedTurnId } : {}),
    ...(record.dialogRequestId ? { dialogRequestId: record.dialogRequestId } : {}),
    deliveryAttemptId: record.deliveryAttemptId ?? null,
    status,
    reconciling: false,
    message: buildRecoveredInputMessage(record.kind, record.status),
    legacyLimited: false,
  };
}

/**
 * Indexes authoritative command and delivery attempt IDs for a single session
 * in one pass over queue and stream events. Callers should invoke this only
 * when there is at least one pending or recovered command to reconcile.
 */
export function indexSessionHistoryCommands(
  sessionId: string,
  queue: readonly QueuedMessage[],
  events: readonly StreamEvent[],
): HistoryCommandIndex {
  const commandIds = new Set<string>();
  const attemptIds = new Set<string>();

  for (const item of queue) {
    if (item.sessionId !== sessionId) continue;
    if (item.intakeCommandId) {
      commandIds.add(item.intakeCommandId);
    }
  }

  for (const ev of events) {
    if (ev.sessionId !== sessionId) continue;
    const payload = ev.payload;
    if (payload.kind === "message" && payload.role === "user") {
      if (payload.commandId) {
        commandIds.add(payload.commandId);
      }
      if (payload.deliveryAttemptId) {
        attemptIds.add(payload.deliveryAttemptId);
      }
    } else if (payload.kind === "queue") {
      if (payload.message?.intakeCommandId) {
        commandIds.add(payload.message.intakeCommandId);
      }
    } else if (payload.kind === "turn") {
      if (payload.deliveryAttemptId) {
        attemptIds.add(payload.deliveryAttemptId);
      }
    }
  }

  return { commandIds, attemptIds };
}

export function isCommandConfirmedInHistory(
  index: HistoryCommandIndex,
  commandId: string,
  deliveryAttemptId: string | null | undefined,
): boolean {
  if (index.commandIds.has(commandId)) return true;
  if (deliveryAttemptId && index.attemptIds.has(deliveryAttemptId)) return true;
  return false;
}

export function isBlockingRecoveredInput(rec: RecoveredInputCommand): boolean {
  return rec.status !== "not_sent";
}

export type InputReceiptClassification =
  | {
      readonly status: "awaiting_sync";
      readonly persistedStatus: "awaiting_sync";
      readonly message: string;
      readonly deliveryAttemptId: string;
    }
  | {
      readonly status: "owner_uncertain";
      readonly persistedStatus: "owner_uncertain";
      readonly message: string;
      readonly deliveryAttemptId: string;
    }
  | {
      readonly status: "not_sent";
      readonly persistedStatus: null;
      readonly message: string;
      readonly deliveryAttemptId: string;
    };

export function classifyInputReceiptForRecovery(
  receipt: Schemas["InputReceipt"],
): InputReceiptClassification {
  if (
    receipt.deliveryState === "delivered" ||
    receipt.deliveryState === "dispatching"
  ) {
    return {
      status: "awaiting_sync",
      persistedStatus: "awaiting_sync",
      message: INPUT_RECEIPT_AWAITING_SYNC_NOTE,
      deliveryAttemptId: receipt.deliveryAttemptId,
    };
  }
  if (receipt.deliveryState === "uncertain") {
    return {
      status: "owner_uncertain",
      persistedStatus: "owner_uncertain",
      message: INPUT_RECEIPT_OWNER_UNCERTAIN_NOTE,
      deliveryAttemptId: receipt.deliveryAttemptId,
    };
  }
  return {
    status: "not_sent",
    persistedStatus: null,
    message: INPUT_RECEIPT_NOT_SENT_NOTE,
    deliveryAttemptId: receipt.deliveryAttemptId,
  };
}

export type ReceiptFetchOutcome =
  | { readonly kind: "legacy"; readonly message: string }
  | { readonly kind: "receipt"; readonly classified: InputReceiptClassification }
  | { readonly kind: "not_found"; readonly message: string }
  | { readonly kind: "error"; readonly message: string };

/**
 * Shared direct receipt reader and classifier for `send`, `steer`, and
 * `queue_promote` commands. Must never be called for `queue` intake commands.
 */
export async function fetchInputReceiptOutcome(
  api: ZavodApi,
  nodeId: string,
  sessionId: string,
  commandId: string,
  node: Pick<NodeInfo, "supportsFirstSendRecovery"> | null | undefined,
): Promise<ReceiptFetchOutcome> {
  if (!supportsFirstSendRecovery(node)) {
    return { kind: "legacy", message: INPUT_LEGACY_RECOVERY_NOTE };
  }
  try {
    const receipt = await api.getInputReceipt(nodeId, sessionId, commandId);
    return {
      kind: "receipt",
      classified: classifyInputReceiptForRecovery(receipt),
    };
  } catch (err) {
    if (err instanceof ApiError && err.isNotFound) {
      return { kind: "not_found", message: INPUT_RECEIPT_NOT_FOUND_NOTE };
    }
    return { kind: "error", message: normalizeSubmissionError(err).message };
  }
}
