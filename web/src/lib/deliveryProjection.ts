import type { AttachmentRef, Schemas, StreamEvent } from "../gen/client.js";

export type InputMode = Schemas["InputMode"];
export type DeliveryState = Schemas["DeliveryState"];
export type DeliveryEvidence = Schemas["DeliveryEvidence"];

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
  readonly lateEvidence: readonly DeliveryEvidence[];
  readonly firstRegisteredSeq?: number;
  readonly outcome: XRayDeliveryOutcome;
  readonly isProblem: boolean;
  readonly hasConflict: boolean;
  readonly restartRequired: boolean;
  readonly errorCodes: readonly string[];
}

export interface ProjectedUserAttempt {
  readonly key: string;
  readonly id: string;
  readonly attemptId: string;
  readonly initialSeq: number;
  readonly createdAt: string;
  readonly turnId?: string;
  readonly text: string;
  readonly attachments: readonly AttachmentRef[];
  readonly streaming: boolean;
  readonly delivery: XRayDeliveryProjection;
}

export interface StreamDeliveryIndex {
  readonly byInitialSeq: ReadonlyMap<number, ProjectedUserAttempt>;
  readonly registeredAtSeq: ReadonlyMap<number, readonly ProjectedUserAttempt[]>;
}

const RESTART_REQUIRED_CODES: ReadonlySet<string> = new Set([
  "steer_left_pending_restart_required",
  "steer_state_uncertain_restart_required",
]);

const POST_WRITE_EVIDENCE: readonly DeliveryEvidence[] = [
  "written",
  "acknowledged",
  "registered",
  "completed",
  "left_pending",
];

interface DeliveryAccumulator {
  readonly attemptId?: string;
  inputMode?: InputMode;
  commandId?: string;
  queueMessageId?: string;
  readonly receiptStates: Set<DeliveryState>;
  readonly evidenceSet: Set<DeliveryEvidence>;
  readonly evidenceEntries: Array<{ evidence: DeliveryEvidence; seq: number }>;
  readonly errorCodes: string[];
  firstRegisteredSeq?: number;
  firstOwnerUncertainSeq?: number;
}

interface AttemptCandidate {
  readonly streamId: string;
  readonly attemptId: string;
  readonly initialSeq: number;
  readonly createdAt: string;
  turnId?: string;
  text: string;
  attachments: AttachmentRef[];
  streaming: boolean;
  readonly acc?: DeliveryAccumulator;
}

function createAccumulator(attemptId?: string): DeliveryAccumulator {
  return {
    ...(attemptId ? { attemptId } : {}),
    receiptStates: new Set<DeliveryState>(),
    evidenceSet: new Set<DeliveryEvidence>(),
    evidenceEntries: [],
    errorCodes: [],
  };
}

function addErrorCode(acc: DeliveryAccumulator, errorCode?: string): void {
  const trimmed = errorCode?.trim();
  if (trimmed && !acc.errorCodes.includes(trimmed)) {
    acc.errorCodes.push(trimmed);
  }
}

function recordMeta(
  acc: DeliveryAccumulator,
  payload: {
    inputMode?: InputMode;
    commandId?: string;
    queueMessageId?: string;
  },
): void {
  if (payload.inputMode && !acc.inputMode) acc.inputMode = payload.inputMode;
  if (payload.commandId && !acc.commandId) acc.commandId = payload.commandId;
  if (payload.queueMessageId && !acc.queueMessageId) {
    acc.queueMessageId = payload.queueMessageId;
  }
}

function recordReceipt(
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

function recordEvidence(
  acc: DeliveryAccumulator,
  evidence: DeliveryEvidence,
  seq: number,
  errorCode?: string,
): void {
  acc.evidenceSet.add(evidence);
  acc.evidenceEntries.push({ evidence, seq });
  if (
    evidence === "registered" &&
    (acc.firstRegisteredSeq === undefined || seq < acc.firstRegisteredSeq)
  ) {
    acc.firstRegisteredSeq = seq;
  }
  addErrorCode(acc, errorCode);
}

function hasDeliveryConflict(
  receiptStates: ReadonlySet<DeliveryState>,
  evidenceSet: ReadonlySet<DeliveryEvidence>,
): boolean {
  if (receiptStates.has("not_sent")) {
    if (
      receiptStates.has("delivered") ||
      receiptStates.has("uncertain") ||
      evidenceSet.has("uncertain") ||
      POST_WRITE_EVIDENCE.some((ev) => evidenceSet.has(ev))
    ) {
      return true;
    }
  }
  if (
    evidenceSet.has("rejected") &&
    (evidenceSet.has("registered") || evidenceSet.has("completed"))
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

function finalizeProjection(acc: DeliveryAccumulator): XRayDeliveryProjection {
  const { receiptStates, evidenceSet, errorCodes } = acc;
  const receiptNotSent = receiptStates.has("not_sent");
  const ownerUncertain = receiptStates.has("uncertain");
  const receiptDelivered = receiptStates.has("delivered");

  let receiptState: DeliveryState | undefined;
  if (receiptNotSent) {
    receiptState = "not_sent";
  } else if (ownerUncertain) {
    receiptState = "uncertain";
  } else if (receiptDelivered) {
    receiptState = "delivered";
  } else if (receiptStates.has("dispatching")) {
    receiptState = "dispatching";
  }

  const lateEvidence: DeliveryEvidence[] = [];
  if (ownerUncertain && acc.firstOwnerUncertainSeq !== undefined) {
    for (const entry of acc.evidenceEntries) {
      if (
        entry.seq > acc.firstOwnerUncertainSeq &&
        entry.evidence !== "uncertain" &&
        !lateEvidence.includes(entry.evidence)
      ) {
        lateEvidence.push(entry.evidence);
      }
    }
  }

  const hasConflict = hasDeliveryConflict(receiptStates, evidenceSet);
  const hasLeftPendingCode = errorCodes.includes("steer_left_pending_restart_required");
  const hasUncertainRestartCode = errorCodes.includes(
    "steer_state_uncertain_restart_required",
  );
  const restartRequired =
    evidenceSet.has("left_pending") ||
    errorCodes.some((code) => RESTART_REQUIRED_CODES.has(code));

  let outcome: XRayDeliveryOutcome;
  if (receiptNotSent) {
    outcome = "not_sent";
  } else if (evidenceSet.has("rejected")) {
    outcome = "rejected";
  } else if (evidenceSet.has("failed")) {
    outcome = "failed";
  } else if (evidenceSet.has("left_pending") || hasLeftPendingCode) {
    outcome = "left_pending";
  } else if (
    ownerUncertain ||
    evidenceSet.has("uncertain") ||
    hasUncertainRestartCode
  ) {
    outcome = "uncertain";
  } else if (evidenceSet.has("completed")) {
    outcome = "completed";
  } else if (evidenceSet.has("registered")) {
    outcome = "registered";
  } else if (evidenceSet.has("acknowledged")) {
    outcome = "acknowledged";
  } else if (evidenceSet.has("written")) {
    outcome = "written";
  } else if (receiptDelivered) {
    outcome = "delivered";
  } else {
    outcome = "dispatching";
  }

  const isProblem =
    outcome === "not_sent" ||
    outcome === "rejected" ||
    outcome === "failed" ||
    outcome === "left_pending" ||
    outcome === "uncertain" ||
    hasConflict ||
    restartRequired;

  return {
    ...(acc.attemptId ? { attemptId: acc.attemptId } : {}),
    ...(acc.inputMode ? { inputMode: acc.inputMode } : {}),
    ...(acc.commandId ? { commandId: acc.commandId } : {}),
    ...(acc.queueMessageId ? { queueMessageId: acc.queueMessageId } : {}),
    ...(receiptState ? { receiptState } : {}),
    ownerUncertain,
    lateEvidence,
    ...(acc.firstRegisteredSeq !== undefined
      ? { firstRegisteredSeq: acc.firstRegisteredSeq }
      : {}),
    outcome,
    isProblem,
    hasConflict,
    restartRequired,
    errorCodes: [...errorCodes],
  };
}

export function normalizeScopedEvents(
  events: readonly StreamEvent[],
  sessionId?: string,
): StreamEvent[] {
  const filtered: StreamEvent[] = [];
  let inOrder = true;
  let prevSeq = -Infinity;

  for (const ev of events) {
    if (sessionId && ev.sessionId !== sessionId) continue;
    if (ev.seq < prevSeq) inOrder = false;
    prevSeq = ev.seq;
    filtered.push(ev);
  }
  if (!inOrder) {
    filtered.sort((a, b) => a.seq - b.seq);
  }

  const deduped: StreamEvent[] = [];
  const seenSeqs = new Set<number>();
  for (const ev of filtered) {
    if (seenSeqs.has(ev.seq)) continue;
    seenSeqs.add(ev.seq);
    deduped.push(ev);
  }
  return deduped;
}

export function projectInlineMessageDelivery(
  payload: {
    inputMode?: InputMode;
    commandId?: string;
    queueMessageId?: string;
    deliveryState?: DeliveryState;
  },
  seq: number,
): XRayDeliveryProjection | undefined {
  if (!payload.deliveryState && !payload.inputMode) {
    return undefined;
  }
  const acc = createAccumulator();
  recordMeta(acc, payload);
  if (payload.deliveryState) {
    recordReceipt(acc, payload.deliveryState, seq);
  }
  return finalizeProjection(acc);
}

function findMatchingCandidate(
  candidates: readonly AttemptCandidate[],
  streamId: string,
  evStreamId: string,
  evTurnId?: string,
): AttemptCandidate | null {
  const pool =
    evStreamId === streamId
      ? candidates.filter((item) => item.streamId === streamId)
      : candidates;
  if (pool.length === 0) return null;

  if (evTurnId) {
    const exact = pool.filter((item) => item.turnId === evTurnId);
    if (exact.length === 1) return exact[0];
    if (exact.length > 1) return null;
    if (pool.length === 1 && pool[0].turnId === undefined) {
      return pool[0];
    }
    return null;
  }

  return pool.length === 1 ? pool[0] : null;
}

export function indexStreamDeliveries(
  events: readonly StreamEvent[],
  streamId: string,
): StreamDeliveryIndex {
  const candidatesByAttemptId = new Map<string, AttemptCandidate[]>();
  const ownedCandidates: AttemptCandidate[] = [];
  const ownedCountByAttemptId = new Map<string, number>();

  // Pass 1a: index user message attempts across all streams by (streamId, turnId, attemptId).
  for (const ev of events) {
    const payload = ev.payload;
    if (
      payload.kind !== "message" ||
      payload.role !== "user" ||
      !payload.deliveryAttemptId
    ) {
      continue;
    }
    const attemptId = payload.deliveryAttemptId;
    let list = candidatesByAttemptId.get(attemptId);
    if (!list) {
      list = [];
      candidatesByAttemptId.set(attemptId, list);
    }

    const sameStream = list.filter((item) => item.streamId === ev.streamId);
    let existing: AttemptCandidate | undefined;
    if (ev.turnId) {
      existing =
        sameStream.find((item) => item.turnId === ev.turnId) ??
        (sameStream.length === 1 && sameStream[0].turnId === undefined
          ? sameStream[0]
          : undefined);
    } else if (sameStream.length === 1 && sameStream[0].turnId === undefined) {
      existing = sameStream[0];
    }

    if (!existing) {
      const isOwned = ev.streamId === streamId;
      const acc = isOwned ? createAccumulator(attemptId) : undefined;
      if (acc) {
        recordMeta(acc, payload);
        if (payload.deliveryState) {
          recordReceipt(acc, payload.deliveryState, ev.seq);
        }
      }
      const created: AttemptCandidate = {
        streamId: ev.streamId,
        attemptId,
        initialSeq: ev.seq,
        createdAt: ev.createdAt,
        ...(ev.turnId ? { turnId: ev.turnId } : {}),
        text: isOwned ? payload.text : "",
        attachments:
          isOwned && payload.attachments ? [...payload.attachments] : [],
        streaming: isOwned ? Boolean(payload.delta) : false,
        ...(acc ? { acc } : {}),
      };
      list.push(created);
      if (isOwned) {
        ownedCandidates.push(created);
        ownedCountByAttemptId.set(
          attemptId,
          (ownedCountByAttemptId.get(attemptId) ?? 0) + 1,
        );
      }
      continue;
    }

    if (ev.turnId && !existing.turnId) {
      existing.turnId = ev.turnId;
    }
    if (!existing.acc) continue;

    recordMeta(existing.acc, payload);
    if (payload.deliveryState) {
      recordReceipt(existing.acc, payload.deliveryState, ev.seq);
    }
    if (payload.delta) {
      existing.text += payload.text;
      existing.streaming = true;
    } else {
      existing.text = payload.text;
      existing.streaming = false;
      if (payload.attachments?.length) {
        existing.attachments = [...payload.attachments];
      }
    }
  }

  // Pass 1b: attach receipts and evidence only when the target attempt is unambiguous.
  for (const ev of events) {
    const payload = ev.payload;
    if (payload.kind !== "turn" || !payload.deliveryAttemptId) continue;
    if (ev.streamId !== streamId && ev.streamId !== "") continue;

    const candidates = candidatesByAttemptId.get(payload.deliveryAttemptId);
    if (!candidates) continue;

    const match = findMatchingCandidate(
      candidates,
      streamId,
      ev.streamId,
      ev.turnId,
    );
    if (!match || match.streamId !== streamId || !match.acc) continue;

    if (ev.turnId && !match.turnId) {
      match.turnId = ev.turnId;
    }
    if (payload.deliveryState !== undefined) {
      recordReceipt(match.acc, payload.deliveryState, ev.seq, payload.errorCode);
    }
    if (payload.deliveryEvidence !== undefined) {
      recordEvidence(
        match.acc,
        payload.deliveryEvidence,
        ev.seq,
        payload.errorCode,
      );
    }
    if (
      payload.deliveryState === undefined &&
      payload.deliveryEvidence === undefined &&
      payload.status === "uncertain"
    ) {
      recordReceipt(match.acc, "uncertain", ev.seq, payload.errorCode);
    }
  }

  const byInitialSeq = new Map<number, ProjectedUserAttempt>();
  const registeredAtSeq = new Map<number, ProjectedUserAttempt[]>();

  for (const draft of ownedCandidates) {
    if (!draft.acc) continue;
    const delivery = finalizeProjection(draft.acc);
    const duplicateInStream =
      (ownedCountByAttemptId.get(draft.attemptId) ?? 0) > 1;
    const id = duplicateInStream
      ? `attempt-${draft.turnId ?? draft.initialSeq}-${draft.attemptId}`
      : `attempt-${draft.attemptId}`;
    const attempt: ProjectedUserAttempt = {
      key: `${draft.initialSeq}:${draft.attemptId}`,
      id,
      attemptId: draft.attemptId,
      initialSeq: draft.initialSeq,
      createdAt: draft.createdAt,
      ...(draft.turnId ? { turnId: draft.turnId } : {}),
      text: draft.text,
      attachments: draft.attachments,
      streaming: draft.streaming,
      delivery,
    };
    byInitialSeq.set(draft.initialSeq, attempt);

    if (
      delivery.inputMode === "steer" &&
      delivery.firstRegisteredSeq !== undefined &&
      delivery.firstRegisteredSeq > draft.initialSeq
    ) {
      let bucket = registeredAtSeq.get(delivery.firstRegisteredSeq);
      if (!bucket) {
        bucket = [];
        registeredAtSeq.set(delivery.firstRegisteredSeq, bucket);
      }
      bucket.push(attempt);
    }
  }

  return { byInitialSeq, registeredAtSeq };
}
