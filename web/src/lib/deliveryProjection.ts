import type {
  AttachmentRef,
  ExecutionSettings,
  MessageOrigin,
  RuntimeSettings,
  Schemas,
  StreamEvent,
} from "../gen/client.js";
import {
  applyDeliveryReceiptPayload,
  createDeliveryAccumulator,
  finalizeDeliveryProjection,
  isDeliveryConfirmedForTurnStart,
  markDeliveryConflict,
  projectInlineMessageDelivery,
  recordDeliveryMessageFrame,
  type DeliveryAccumulator,
  type DeliveryEvidence,
  type DeliveryState,
  type InputMode,
  type XRayDeliveryOutcome,
  type XRayDeliveryProjection,
} from "./deliveryFacts.js";

export type {
  DeliveryEvidence,
  DeliveryState,
  InputMode,
  XRayDeliveryOutcome,
  XRayDeliveryProjection,
};
export { isDeliveryConfirmedForTurnStart, projectInlineMessageDelivery };

export interface AttemptReceiptRuntimeSettings {
  readonly seq: number;
  readonly runtimeSettings: RuntimeSettings;
}

export interface ProjectedUserAttempt {
  readonly key: string;
  readonly id: string;
  readonly attemptId: string;
  readonly initialSeq: number;
  readonly createdAt: string;
  readonly turnId?: string;
  readonly hasExplicitTurnId: boolean;
  readonly text: string;
  readonly origin?: MessageOrigin;
  readonly attachments: readonly AttachmentRef[];
  readonly secretFiles: readonly Schemas["SecretFileRef"][];
  readonly streaming: boolean;
  readonly delivery: XRayDeliveryProjection;
  readonly savedSettings?: ExecutionSettings;
  readonly receiptRuntimeSettings?: AttemptReceiptRuntimeSettings;
}

export interface StreamDeliveryIndex {
  readonly byInitialSeq: ReadonlyMap<number, ProjectedUserAttempt>;
  readonly registeredAtSeq: ReadonlyMap<number, readonly ProjectedUserAttempt[]>;
  readonly inlineByInitialSeq: ReadonlyMap<number, XRayDeliveryProjection>;
  readonly mergedInlineSeqs: ReadonlySet<number>;
  readonly mergedInlineTargetBySeq: ReadonlyMap<number, number>;
}

export interface PreparedStreamHistory {
  readonly sessionId?: string;
  readonly streamId: string;
  readonly scopedEvents: readonly StreamEvent[];
  readonly deliveries: StreamDeliveryIndex;
}

type MessagePayload = Extract<StreamEvent["payload"], { kind: "message" }>;
type TurnPayload = Extract<StreamEvent["payload"], { kind: "turn" }>;

interface PendingTurnlessReceipt {
  readonly evTurnId?: string;
  readonly seq: number;
  readonly createdAt?: string;
  readonly payload: TurnPayload;
}

interface AttemptCandidate {
  readonly streamId: string;
  readonly attemptId: string;
  readonly initialSeq: number;
  readonly createdAt: string;
  turnId?: string;
  hasExplicitTurnId: boolean;
  text: string;
  origin?: MessageOrigin;
  attachments: AttachmentRef[];
  secretFiles: Schemas["SecretFileRef"][];
  streaming: boolean;
  readonly acc?: DeliveryAccumulator;
  savedSettings?: ExecutionSettings;
  receiptRuntimeSettings?: AttemptReceiptRuntimeSettings;
  pendingReceipts?: PendingTurnlessReceipt[];
}

interface InlineDraft {
  readonly initialSeq: number;
  readonly turnId?: string;
  readonly acc: DeliveryAccumulator;
  hasDeliveryInfo: boolean;
}

interface MessageIndexState {
  readonly candidatesByAttemptId: Map<string, AttemptCandidate[]>;
  readonly ownedCandidates: AttemptCandidate[];
  readonly ownedCountByAttemptId: Map<string, number>;
  readonly inlineDrafts: InlineDraft[];
  readonly mergedInlineSeqs: Set<number>;
  readonly mergedInlineTargetBySeq: Map<number, number>;
  openInline: InlineDraft | null;
}

function normalizeTurnId(turnId?: string): string | undefined {
  const trimmed = turnId?.trim();
  return trimmed ? trimmed : undefined;
}

function breaksInlineUserSequence(payload: StreamEvent["payload"]): boolean {
  if (
    payload.kind === "stream" ||
    payload.kind === "queue" ||
    payload.kind === "session" ||
    payload.kind === "context" ||
    payload.kind === "handoff"
  ) {
    return false;
  }
  return !(payload.kind === "turn" && payload.deliveryAttemptId);
}

function canMergeInlineUserDelta(
  openInline: InlineDraft | null,
  evTurnId: string | undefined,
  payload: MessagePayload,
): openInline is InlineDraft {
  if (!payload.delta || !openInline) return false;
  if (openInline.turnId !== evTurnId) return false;
  if (
    openInline.acc.inputMode &&
    payload.inputMode &&
    openInline.acc.inputMode !== payload.inputMode
  ) {
    return false;
  }
  if (
    openInline.acc.commandId &&
    payload.commandId &&
    openInline.acc.commandId !== payload.commandId
  ) {
    return false;
  }
  if (
    openInline.acc.queueMessageId &&
    payload.queueMessageId &&
    openInline.acc.queueMessageId !== payload.queueMessageId
  ) {
    return false;
  }
  return true;
}

function indexInlineUserMessage(
  state: MessageIndexState,
  ev: StreamEvent,
  evTurnId: string | undefined,
  payload: MessagePayload,
): void {
  if (canMergeInlineUserDelta(state.openInline, evTurnId, payload)) {
    recordDeliveryMessageFrame(state.openInline.acc, payload, ev.seq);
    if (payload.deliveryState || payload.inputMode) {
      state.openInline.hasDeliveryInfo = true;
    }
    state.mergedInlineSeqs.add(ev.seq);
    state.mergedInlineTargetBySeq.set(ev.seq, state.openInline.initialSeq);
    return;
  }

  const acc = createDeliveryAccumulator();
  recordDeliveryMessageFrame(acc, payload, ev.seq);
  const draft: InlineDraft = {
    initialSeq: ev.seq,
    ...(evTurnId ? { turnId: evTurnId } : {}),
    acc,
    hasDeliveryInfo: Boolean(payload.deliveryState || payload.inputMode),
  };
  state.inlineDrafts.push(draft);
  state.openInline = payload.delta ? draft : null;
}

function findExistingAttemptDraft(
  list: readonly AttemptCandidate[],
  evStreamId: string,
  evTurnId: string | undefined,
): AttemptCandidate | undefined {
  const sameStream = list.filter((item) => item.streamId === evStreamId);
  if (evTurnId) {
    return (
      sameStream.find((item) => item.turnId === evTurnId) ??
      (sameStream.length === 1 && sameStream[0].turnId === undefined
        ? sameStream[0]
        : undefined)
    );
  }
  return sameStream.length === 1 && sameStream[0].turnId === undefined
    ? sameStream[0]
    : undefined;
}

function indexAttemptUserMessage(
  state: MessageIndexState,
  ev: StreamEvent,
  evTurnId: string | undefined,
  payload: MessagePayload,
  isOwnStream: boolean,
): void {
  const attemptId = payload.deliveryAttemptId;
  if (!attemptId) return;

  let list = state.candidatesByAttemptId.get(attemptId);
  if (!list) {
    list = [];
    state.candidatesByAttemptId.set(attemptId, list);
  }

  const existing = findExistingAttemptDraft(list, ev.streamId, evTurnId);
  if (!existing) {
    const acc = isOwnStream ? createDeliveryAccumulator(attemptId) : undefined;
    if (acc) {
      recordDeliveryMessageFrame(acc, payload, ev.seq);
    }
    const created: AttemptCandidate = {
      streamId: ev.streamId,
      attemptId,
      initialSeq: ev.seq,
      createdAt: ev.createdAt,
      ...(evTurnId ? { turnId: evTurnId } : {}),
      hasExplicitTurnId: evTurnId !== undefined,
      text: isOwnStream ? payload.text : "",
      ...(isOwnStream && payload.origin ? { origin: payload.origin } : {}),
      attachments:
        isOwnStream && payload.attachments ? [...payload.attachments] : [],
      secretFiles:
        isOwnStream && payload.secretFiles ? [...payload.secretFiles] : [],
      streaming: isOwnStream ? Boolean(payload.delta) : false,
      ...(acc ? { acc } : {}),
      ...(isOwnStream && payload.savedSettings
        ? { savedSettings: payload.savedSettings }
        : {}),
    };
    list.push(created);
    if (isOwnStream) {
      state.ownedCandidates.push(created);
      state.ownedCountByAttemptId.set(
        attemptId,
        (state.ownedCountByAttemptId.get(attemptId) ?? 0) + 1,
      );
    }
    return;
  }

  if (evTurnId && !existing.turnId) {
    existing.turnId = evTurnId;
    existing.hasExplicitTurnId = true;
  }
  if (!existing.acc) return;

  if (!existing.savedSettings && payload.savedSettings) {
    existing.savedSettings = payload.savedSettings;
  }
  if (!existing.origin && payload.origin) {
    existing.origin = payload.origin;
  }
  recordDeliveryMessageFrame(existing.acc, payload, ev.seq);

  if (payload.delta) {
    existing.text += payload.text;
    existing.streaming = true;
  } else {
    existing.text = payload.text;
    existing.streaming = false;
    if (payload.attachments?.length) {
      existing.attachments = [...payload.attachments];
    }
    if (payload.secretFiles?.length) {
      existing.secretFiles = [...payload.secretFiles];
    }
  }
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
    return pool.length === 1 && pool[0].turnId === undefined ? pool[0] : null;
  }

  return pool.length === 1 ? pool[0] : null;
}

function applyReceiptToAttempt(
  draft: AttemptCandidate,
  payload: TurnPayload,
  seq: number,
  evTurnId?: string,
  createdAt?: string,
): void {
  if (!draft.acc) return;
  applyDeliveryReceiptPayload(draft.acc, payload, seq, createdAt);
  if (
    evTurnId &&
    payload.runtimeSettings &&
    (!draft.receiptRuntimeSettings || seq >= draft.receiptRuntimeSettings.seq)
  ) {
    draft.receiptRuntimeSettings = {
      seq,
      runtimeSettings: payload.runtimeSettings,
    };
  }
}

function attachStreamReceipts(
  events: readonly StreamEvent[],
  streamId: string,
  candidatesByAttemptId: ReadonlyMap<string, readonly AttemptCandidate[]>,
): void {
  if (candidatesByAttemptId.size === 0) return;

  for (const ev of events) {
    const payload = ev.payload;
    if (payload.kind !== "turn" || !payload.deliveryAttemptId) continue;
    if (ev.streamId !== streamId && ev.streamId !== "") continue;

    const candidates = candidatesByAttemptId.get(payload.deliveryAttemptId);
    if (!candidates) continue;

    const evTurnId = normalizeTurnId(ev.turnId);
    const match = findMatchingCandidate(candidates, streamId, ev.streamId, evTurnId);
    if (!match || match.streamId !== streamId || !match.acc) continue;

    if (!match.hasExplicitTurnId) {
      if (!match.pendingReceipts) {
        match.pendingReceipts = [];
      }
      match.pendingReceipts.push({ evTurnId, seq: ev.seq, createdAt: ev.createdAt, payload });
      continue;
    }

    applyReceiptToAttempt(match, payload, ev.seq, evTurnId, ev.createdAt);
  }
}

function resolvePendingTurnlessReceipts(draft: AttemptCandidate): void {
  if (!draft.acc || !draft.pendingReceipts || draft.pendingReceipts.length === 0) {
    return;
  }
  const receiptTurnIds = new Set<string>();
  for (const entry of draft.pendingReceipts) {
    if (entry.evTurnId) {
      receiptTurnIds.add(entry.evTurnId);
    }
  }
  if (receiptTurnIds.size > 1) {
    // Receipts claim conflicting turnIds for one turnless attempt: do not guess
    // an address or fabricate an owner receipt, but surface the conflict honestly.
    markDeliveryConflict(draft.acc);
    return;
  }
  if (receiptTurnIds.size === 1) {
    draft.turnId = receiptTurnIds.values().next().value;
  }
  for (const entry of draft.pendingReceipts) {
    applyReceiptToAttempt(draft, entry.payload, entry.seq, entry.evTurnId, entry.createdAt);
  }
}

function buildProjectedAttempt(
  draft: AttemptCandidate,
  ownedCountByAttemptId: ReadonlyMap<string, number>,
): ProjectedUserAttempt | null {
  if (!draft.acc) return null;
  resolvePendingTurnlessReceipts(draft);

  const delivery = finalizeDeliveryProjection(draft.acc);
  const duplicateInStream =
    (ownedCountByAttemptId.get(draft.attemptId) ?? 0) > 1;
  const id = duplicateInStream
    ? `attempt-${draft.turnId ?? draft.initialSeq}-${draft.attemptId}`
    : `attempt-${draft.attemptId}`;

  return {
    key: `${draft.initialSeq}:${draft.attemptId}`,
    id,
    attemptId: draft.attemptId,
    initialSeq: draft.initialSeq,
    createdAt: draft.createdAt,
    ...(draft.turnId ? { turnId: draft.turnId } : {}),
    hasExplicitTurnId: draft.hasExplicitTurnId,
    text: draft.text,
    ...(draft.origin ? { origin: draft.origin } : {}),
    attachments: draft.attachments,
    secretFiles: draft.secretFiles,
    streaming: draft.streaming,
    delivery,
    ...(draft.savedSettings ? { savedSettings: draft.savedSettings } : {}),
    ...(draft.receiptRuntimeSettings
      ? { receiptRuntimeSettings: draft.receiptRuntimeSettings }
      : {}),
  };
}

export function normalizeScopedEvents(
  events: readonly StreamEvent[],
  sessionId?: string,
): readonly StreamEvent[] {
  let needsCopy = false;
  let prevSeq = -Infinity;

  for (const ev of events) {
    if ((sessionId && ev.sessionId !== sessionId) || ev.seq <= prevSeq) {
      needsCopy = true;
      break;
    }
    prevSeq = ev.seq;
  }
  if (!needsCopy) {
    return events;
  }

  const filtered: StreamEvent[] = [];
  let inOrder = true;
  prevSeq = -Infinity;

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

export function indexStreamDeliveries(
  events: readonly StreamEvent[],
  streamId: string,
): StreamDeliveryIndex {
  const state: MessageIndexState = {
    candidatesByAttemptId: new Map<string, AttemptCandidate[]>(),
    ownedCandidates: [],
    ownedCountByAttemptId: new Map<string, number>(),
    inlineDrafts: [],
    mergedInlineSeqs: new Set<number>(),
    mergedInlineTargetBySeq: new Map<number, number>(),
    openInline: null,
  };

  for (const ev of events) {
    const payload = ev.payload;
    const isOwnStream = ev.streamId === streamId;

    if (payload.kind !== "message" || payload.role !== "user") {
      if (isOwnStream && breaksInlineUserSequence(payload)) {
        state.openInline = null;
      }
      continue;
    }

    const evTurnId = normalizeTurnId(ev.turnId);
    if (!payload.deliveryAttemptId) {
      if (isOwnStream) {
        indexInlineUserMessage(state, ev, evTurnId, payload);
      }
      continue;
    }

    if (isOwnStream) {
      state.openInline = null;
    }
    indexAttemptUserMessage(state, ev, evTurnId, payload, isOwnStream);
  }

  attachStreamReceipts(events, streamId, state.candidatesByAttemptId);

  const byInitialSeq = new Map<number, ProjectedUserAttempt>();
  const registeredAtSeq = new Map<number, ProjectedUserAttempt[]>();

  for (const draft of state.ownedCandidates) {
    const attempt = buildProjectedAttempt(draft, state.ownedCountByAttemptId);
    if (!attempt) continue;
    byInitialSeq.set(attempt.initialSeq, attempt);

    if (
      attempt.delivery.inputMode === "steer" &&
      attempt.delivery.firstRegisteredSeq !== undefined &&
      attempt.delivery.firstRegisteredSeq > attempt.initialSeq
    ) {
      let bucket = registeredAtSeq.get(attempt.delivery.firstRegisteredSeq);
      if (!bucket) {
        bucket = [];
        registeredAtSeq.set(attempt.delivery.firstRegisteredSeq, bucket);
      }
      bucket.push(attempt);
    }
  }

  const inlineByInitialSeq = new Map<number, XRayDeliveryProjection>();
  for (const draft of state.inlineDrafts) {
    if (!draft.hasDeliveryInfo) continue;
    inlineByInitialSeq.set(draft.initialSeq, finalizeDeliveryProjection(draft.acc));
  }

  return {
    byInitialSeq,
    registeredAtSeq,
    inlineByInitialSeq,
    mergedInlineSeqs: state.mergedInlineSeqs,
    mergedInlineTargetBySeq: state.mergedInlineTargetBySeq,
  };
}

export const EMPTY_STREAM_DELIVERY_INDEX: StreamDeliveryIndex = {
  byInitialSeq: new Map<number, ProjectedUserAttempt>(),
  registeredAtSeq: new Map<number, readonly ProjectedUserAttempt[]>(),
  inlineByInitialSeq: new Map<number, XRayDeliveryProjection>(),
  mergedInlineSeqs: new Set<number>(),
  mergedInlineTargetBySeq: new Map<number, number>(),
};

/**
 * Normalizes scoped events and indexes deliveries for a single stream in one
 * reusable pass without introducing a stateful cache.
 */
export function prepareStreamHistory(
  events: readonly StreamEvent[],
  streamId: string,
  sessionId?: string,
): PreparedStreamHistory {
  const scopedEvents = normalizeScopedEvents(events, sessionId);
  const deliveries = indexStreamDeliveries(scopedEvents, streamId);
  return {
    ...(sessionId !== undefined ? { sessionId } : {}),
    streamId,
    scopedEvents,
    deliveries,
  };
}
