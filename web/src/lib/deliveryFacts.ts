import type { Schemas, StreamEvent } from "../gen/client.js";

export type InputMode = Schemas["InputMode"];
export type DeliveryState = Schemas["DeliveryState"];
export type DeliveryEvidence = Schemas["DeliveryEvidence"];

export function isTurnDeliveryReceipt(
  payload: Extract<StreamEvent["payload"], { kind: "turn" }>,
): boolean {
  return (
    payload.deliveryAttemptId !== undefined ||
    payload.deliveryState !== undefined ||
    payload.deliveryEvidence !== undefined
  );
}

export type XRayDeliveryOutcome =
  | "dispatching"
  | "written"
  | "acknowledged"
  | "delivered"
  | "registered"
  | "completed"
  | "not_sent"
  | "rejected"
  | "failed"
  | "left_pending"
  | "uncertain";

export interface XRayDeliveryProjection {
  readonly attemptId?: string;
  readonly inputMode?: InputMode;
  readonly commandId?: string;
  readonly queueMessageId?: string;
  readonly receiptState?: DeliveryState;
  readonly ownerUncertain: boolean;
  readonly evidence: readonly DeliveryEvidence[];
  readonly lateEvidence: readonly DeliveryEvidence[];
  readonly firstRegisteredSeq?: number;
  readonly firstRegisteredAt?: string;
  readonly outcome: XRayDeliveryOutcome;
  readonly isProblem: boolean;
  readonly hasConflict: boolean;
  readonly restartRequired: boolean;
  readonly errorCodes: readonly string[];
  readonly rejectedErrorCodes?: readonly string[];
}

export interface DeliveryAccumulator {
  readonly attemptId?: string;
  inputMode?: InputMode;
  commandId?: string;
  queueMessageId?: string;
  readonly receiptStates: Set<DeliveryState>;
  readonly evidenceSet: Set<DeliveryEvidence>;
  readonly evidenceEntries: Array<{ evidence: DeliveryEvidence; seq: number }>;
  readonly errorCodes: string[];
  readonly rejectedErrorCodes: string[];
  firstRegisteredSeq?: number;
  firstRegisteredAt?: string;
  firstOwnerUncertainSeq?: number;
  hasExplicitConflict: boolean;
}

export interface DeliveryMetaFields {
  readonly inputMode?: InputMode;
  readonly commandId?: string;
  readonly queueMessageId?: string;
}

export interface InlineMessageDeliveryFields extends DeliveryMetaFields {
  readonly deliveryState?: DeliveryState;
}

const RESTART_REQUIRED_CODES: ReadonlySet<string> = new Set([
  "steer_left_pending_restart_required",
  "steer_state_uncertain_restart_required",
]);

const NON_WRITE_POST_EVIDENCE: readonly DeliveryEvidence[] = [
  "acknowledged",
  "registered",
  "completed",
  "left_pending",
];

export function createDeliveryAccumulator(attemptId?: string): DeliveryAccumulator {
  return {
    ...(attemptId ? { attemptId } : {}),
    receiptStates: new Set<DeliveryState>(),
    evidenceSet: new Set<DeliveryEvidence>(),
    evidenceEntries: [],
    errorCodes: [],
    rejectedErrorCodes: [],
    hasExplicitConflict: false,
  };
}

function pushUniqueCode(target: string[], errorCode?: string): void {
  const trimmed = errorCode?.trim();
  if (trimmed && !target.includes(trimmed)) {
    target.push(trimmed);
  }
}

function addErrorCode(acc: DeliveryAccumulator, errorCode?: string): void {
  pushUniqueCode(acc.errorCodes, errorCode);
}

export function recordDeliveryMeta(
  acc: DeliveryAccumulator,
  payload: DeliveryMetaFields,
): void {
  if (payload.inputMode && !acc.inputMode) acc.inputMode = payload.inputMode;
  if (payload.commandId && !acc.commandId) acc.commandId = payload.commandId;
  if (payload.queueMessageId && !acc.queueMessageId) {
    acc.queueMessageId = payload.queueMessageId;
  }
}

export function recordDeliveryReceipt(
  acc: DeliveryAccumulator,
  state: DeliveryState,
  seq: number,
  errorCode?: string,
): void {
  acc.receiptStates.add(state);
  if (
    state === "uncertain" &&
    (acc.firstOwnerUncertainSeq === undefined || seq < acc.firstOwnerUncertainSeq)
  ) {
    acc.firstOwnerUncertainSeq = seq;
  }
  addErrorCode(acc, errorCode);
}

export function recordDeliveryEvidence(
  acc: DeliveryAccumulator,
  evidence: DeliveryEvidence,
  seq: number,
  errorCode?: string,
  createdAt?: string,
): void {
  acc.evidenceSet.add(evidence);
  acc.evidenceEntries.push({ evidence, seq });
  if (
    evidence === "registered" &&
    (acc.firstRegisteredSeq === undefined || seq < acc.firstRegisteredSeq)
  ) {
    acc.firstRegisteredSeq = seq;
    const trimmedAt = createdAt?.trim();
    acc.firstRegisteredAt = trimmedAt ? trimmedAt : undefined;
  }
  if (evidence === "rejected") {
    pushUniqueCode(acc.rejectedErrorCodes, errorCode);
  }
  addErrorCode(acc, errorCode);
}

export function recordDeliveryMessageFrame(
  acc: DeliveryAccumulator,
  payload: InlineMessageDeliveryFields,
  seq: number,
): void {
  recordDeliveryMeta(acc, payload);
  if (payload.deliveryState) {
    recordDeliveryReceipt(acc, payload.deliveryState, seq);
  }
}

export function applyDeliveryReceiptPayload(
  acc: DeliveryAccumulator,
  payload: Extract<StreamEvent["payload"], { kind: "turn" }>,
  seq: number,
  createdAt?: string,
): void {
  if (payload.deliveryState !== undefined) {
    recordDeliveryReceipt(acc, payload.deliveryState, seq, payload.errorCode);
  }
  if (payload.deliveryEvidence !== undefined) {
    recordDeliveryEvidence(acc, payload.deliveryEvidence, seq, payload.errorCode, createdAt);
  }
  if (
    payload.deliveryState === undefined &&
    payload.deliveryEvidence === undefined &&
    payload.status === "uncertain"
  ) {
    recordDeliveryReceipt(acc, "uncertain", seq, payload.errorCode);
  }
}

export function markDeliveryConflict(acc: DeliveryAccumulator): void {
  acc.hasExplicitConflict = true;
}

export function hasDeliveryConflict(
  receiptStates: ReadonlySet<DeliveryState>,
  evidenceSet: ReadonlySet<DeliveryEvidence>,
): boolean {
  if (receiptStates.has("not_sent")) {
    if (
      receiptStates.has("delivered") ||
      receiptStates.has("uncertain") ||
      evidenceSet.has("uncertain") ||
      NON_WRITE_POST_EVIDENCE.some((ev) => evidenceSet.has(ev)) ||
      (evidenceSet.has("written") && !evidenceSet.has("rejected"))
    ) {
      return true;
    }
  }
  if (
    evidenceSet.has("rejected") &&
    (evidenceSet.has("acknowledged") ||
      evidenceSet.has("registered") ||
      evidenceSet.has("completed") ||
      evidenceSet.has("left_pending"))
  ) {
    return true;
  }
  if (
    evidenceSet.has("completed") &&
    (evidenceSet.has("failed") ||
      evidenceSet.has("left_pending") ||
      evidenceSet.has("uncertain"))
  ) {
    return true;
  }
  return evidenceSet.has("failed") && evidenceSet.has("left_pending");
}

function resolveReceiptState(
  receiptStates: ReadonlySet<DeliveryState>,
): DeliveryState | undefined {
  if (receiptStates.has("not_sent")) return "not_sent";
  if (receiptStates.has("uncertain")) return "uncertain";
  if (receiptStates.has("delivered")) return "delivered";
  if (receiptStates.has("dispatching")) return "dispatching";
  return undefined;
}

function collectLateEvidence(
  acc: DeliveryAccumulator,
  ownerUncertain: boolean,
): DeliveryEvidence[] {
  const lateEvidence: DeliveryEvidence[] = [];
  if (!ownerUncertain || acc.firstOwnerUncertainSeq === undefined) {
    return lateEvidence;
  }
  for (const entry of acc.evidenceEntries) {
    if (
      entry.seq > acc.firstOwnerUncertainSeq &&
      entry.evidence !== "uncertain" &&
      !lateEvidence.includes(entry.evidence)
    ) {
      lateEvidence.push(entry.evidence);
    }
  }
  return lateEvidence;
}

function resolveDeliveryOutcome(
  receiptStates: ReadonlySet<DeliveryState>,
  evidenceSet: ReadonlySet<DeliveryEvidence>,
  errorCodes: readonly string[],
): XRayDeliveryOutcome {
  if (evidenceSet.has("rejected")) return "rejected";
  if (receiptStates.has("not_sent")) return "not_sent";
  if (evidenceSet.has("failed")) return "failed";
  if (
    evidenceSet.has("left_pending") ||
    errorCodes.includes("steer_left_pending_restart_required")
  ) {
    return "left_pending";
  }
  if (
    receiptStates.has("uncertain") ||
    evidenceSet.has("uncertain") ||
    errorCodes.includes("steer_state_uncertain_restart_required")
  ) {
    return "uncertain";
  }
  if (evidenceSet.has("completed")) return "completed";
  if (evidenceSet.has("registered")) return "registered";
  if (evidenceSet.has("acknowledged")) return "acknowledged";
  if (evidenceSet.has("written")) return "written";
  if (receiptStates.has("delivered")) return "delivered";
  return "dispatching";
}

export function finalizeDeliveryProjection(
  acc: DeliveryAccumulator,
): XRayDeliveryProjection {
  const { receiptStates, evidenceSet, errorCodes } = acc;
  const ownerUncertain = receiptStates.has("uncertain");
  const receiptState = resolveReceiptState(receiptStates);
  const lateEvidence = collectLateEvidence(acc, ownerUncertain);
  const hasConflict =
    acc.hasExplicitConflict || hasDeliveryConflict(receiptStates, evidenceSet);
  const restartRequired =
    evidenceSet.has("left_pending") ||
    errorCodes.some((code) => RESTART_REQUIRED_CODES.has(code));
  const outcome = resolveDeliveryOutcome(receiptStates, evidenceSet, errorCodes);

  const isProblem =
    outcome === "not_sent" ||
    outcome === "rejected" ||
    outcome === "failed" ||
    outcome === "left_pending" ||
    outcome === "uncertain" ||
    ownerUncertain ||
    hasConflict ||
    restartRequired;

  return {
    ...(acc.attemptId ? { attemptId: acc.attemptId } : {}),
    ...(acc.inputMode ? { inputMode: acc.inputMode } : {}),
    ...(acc.commandId ? { commandId: acc.commandId } : {}),
    ...(acc.queueMessageId ? { queueMessageId: acc.queueMessageId } : {}),
    ...(receiptState ? { receiptState } : {}),
    ownerUncertain,
    evidence: Array.from(evidenceSet),
    lateEvidence,
    ...(acc.firstRegisteredSeq !== undefined
      ? { firstRegisteredSeq: acc.firstRegisteredSeq }
      : {}),
    ...(acc.firstRegisteredAt !== undefined
      ? { firstRegisteredAt: acc.firstRegisteredAt }
      : {}),
    outcome,
    isProblem,
    hasConflict,
    restartRequired,
    errorCodes: [...errorCodes],
    ...(acc.rejectedErrorCodes.length > 0
      ? { rejectedErrorCodes: [...acc.rejectedErrorCodes] }
      : {}),
  };
}

/**
 * Strict turn-start confirmation rule shared by active root turn resolution.
 * Rejects any problem, conflict, restart-required, dispatching-only, or
 * write-only (`written` without owner `delivered`) delivery.
 */
export function isDeliveryConfirmedForTurnStart(
  delivery: XRayDeliveryProjection,
): boolean {
  if (delivery.isProblem) return false;
  return (
    delivery.receiptState === "delivered" ||
    delivery.outcome === "delivered" ||
    delivery.outcome === "acknowledged" ||
    delivery.outcome === "registered" ||
    delivery.outcome === "completed"
  );
}

export function projectInlineMessageDelivery(
  payload: InlineMessageDeliveryFields,
  seq: number,
): XRayDeliveryProjection | undefined {
  if (!payload.deliveryState && !payload.inputMode) {
    return undefined;
  }
  const acc = createDeliveryAccumulator();
  recordDeliveryMessageFrame(acc, payload, seq);
  return finalizeDeliveryProjection(acc);
}
