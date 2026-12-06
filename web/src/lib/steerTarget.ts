import type {
  Capabilities,
  NodeInfo,
  Session,
  Stream,
  StreamEvent,
} from "../gen/client.js";
import { normalizeScopedEvents } from "./deliveryProjection.js";

export type SteerUnavailableReasonCode =
  | "not_busy"
  | "harness_unsupported"
  | "node_unsupported"
  | "turn_unconfirmed";

export type SteerAvailability =
  | { readonly ok: true; readonly expectedTurnId: string }
  | {
      readonly ok: false;
      readonly reasonCode: SteerUnavailableReasonCode;
      readonly reason: string;
    };

export interface ResolveSteerAvailabilityInput {
  readonly session: Pick<Session, "id" | "status"> | null;
  readonly streams: readonly Stream[];
  readonly events: readonly StreamEvent[];
  readonly node: Pick<NodeInfo, "supportsGuardedDelivery"> | null | undefined;
  readonly capabilities: Pick<Capabilities, "supportsSteer"> | undefined;
  readonly restarting?: boolean;
  readonly activeRootTurnId?: string | null;
}

const TERMINAL_TURN_STATUSES: ReadonlySet<string> = new Set([
  "completed",
  "failed",
  "interrupted",
  "uncertain",
]);

const NEGATIVE_DELIVERY_STATES: ReadonlySet<string> = new Set([
  "not_sent",
  "uncertain",
]);

const NEGATIVE_DELIVERY_EVIDENCE: ReadonlySet<string> = new Set([
  "rejected",
  "failed",
  "left_pending",
  "uncertain",
]);

const CONFIRMED_DELIVERY_EVIDENCE: ReadonlySet<string> = new Set([
  "acknowledged",
  "registered",
  "completed",
]);

interface AttemptCandidate {
  readonly streamId: string;
  readonly turnId?: string;
  readonly isRegularRootUser: boolean;
}

interface AttemptOutcome {
  confirmed: boolean;
  rejected: boolean;
}

function isTurnLifecycleEvent(
  payload: Extract<StreamEvent["payload"], { kind: "turn" }>,
): boolean {
  return (
    payload.deliveryAttemptId === undefined &&
    payload.deliveryState === undefined &&
    payload.deliveryEvidence === undefined
  );
}

/**
 * Capability check for guarded delivery endpoints (`/steer`, versioned queue edits).
 * Never inferred from harness name, network state, or error responses.
 */
export function supportsGuardedDelivery(
  node: Pick<NodeInfo, "supportsGuardedDelivery"> | null | undefined,
): boolean {
  return node?.supportsGuardedDelivery === true;
}

/**
 * Finds the canonical root stream strictly by `role === "root"`.
 * Never falls back to an arbitrary child/subagent stream.
 */
export function findCanonicalRootStreamId(
  streams: readonly Stream[],
): string | null {
  const root = streams.find((stream) => stream.role === "root");
  return root ? root.id : null;
}

/**
 * Resolves the canonical active root turnId from authoritative root-stream events.
 *
 * Rules:
 * - Only active root-turn session states (`running`, `waiting_input`) without a
 *   pending restart can have an active root turn.
 * - Only authoritative root `turn(started)` events or confirmed regular root user
 *   messages (including queue dispatches, and plain initial user messages for
 *   harnesses that do not emit a separate `turn(started)`) can open a turn.
 * - Terminal root `turn` events (`completed`, `failed`, `interrupted`, `uncertain`)
 *   close that turn permanently.
 * - Steer messages, child/subagent events, assistant text, thinking, tool calls,
 *   dialogs, late delivery receipts, and write-only (`written`) evidence never
 *   open, reopen, or fabricate an active turn.
 */
export function resolveActiveRootTurnId(
  session: Pick<Session, "id" | "status"> | null,
  streams: readonly Stream[],
  events: readonly StreamEvent[],
  restarting = false,
): string | null {
  if (!session || restarting) return null;
  if (session.status !== "running" && session.status !== "waiting_input") {
    return null;
  }

  const rootStreamId = findCanonicalRootStreamId(streams);
  if (!rootStreamId) return null;

  const scoped = normalizeScopedEvents(events, session.id);

  // Lightweight pass 1: track delivery confirmation/rejection for regular root user attempts
  // without building a full delivery projection.
  const candidatesByAttemptId = new Map<string, AttemptCandidate[]>();
  const outcomeByKey = new Map<string, AttemptOutcome>();

  const getOrCreateOutcome = (attemptId: string, turnId: string): AttemptOutcome => {
    const key = `${attemptId}\u0000${turnId}`;
    let state = outcomeByKey.get(key);
    if (!state) {
      state = { confirmed: false, rejected: false };
      outcomeByKey.set(key, state);
    }
    return state;
  };

  for (const ev of scoped) {
    const payload = ev.payload;
    if (
      payload.kind !== "message" ||
      payload.role !== "user" ||
      !payload.deliveryAttemptId
    ) {
      continue;
    }
    const attemptId = payload.deliveryAttemptId;
    const turnId = ev.turnId?.trim() || undefined;
    let list = candidatesByAttemptId.get(attemptId);
    if (!list) {
      list = [];
      candidatesByAttemptId.set(attemptId, list);
    }
    const isRegularRootUser =
      ev.streamId === rootStreamId &&
      payload.inputMode !== "steer" &&
      turnId !== undefined;
    const exists = list.some(
      (c) => c.streamId === ev.streamId && c.turnId === turnId,
    );
    if (!exists) {
      list.push({
        streamId: ev.streamId,
        ...(turnId ? { turnId } : {}),
        isRegularRootUser,
      });
    }
    if (isRegularRootUser && turnId) {
      const state = getOrCreateOutcome(attemptId, turnId);
      if (
        payload.deliveryState !== undefined &&
        NEGATIVE_DELIVERY_STATES.has(payload.deliveryState)
      ) {
        state.rejected = true;
      } else if (payload.deliveryState === "delivered") {
        state.confirmed = true;
      }
    }
  }

  if (candidatesByAttemptId.size > 0) {
    for (const ev of scoped) {
      const payload = ev.payload;
      if (payload.kind !== "turn" || !payload.deliveryAttemptId) continue;
      if (ev.streamId !== rootStreamId && ev.streamId !== "") continue;

      const candidates = candidatesByAttemptId.get(payload.deliveryAttemptId);
      if (!candidates) continue;

      const evTurnId = ev.turnId?.trim() || undefined;
      const pool =
        ev.streamId === rootStreamId
          ? candidates.filter((c) => c.streamId === rootStreamId)
          : candidates;
      let matched: AttemptCandidate | null = null;
      if (evTurnId) {
        const exact = pool.filter((c) => c.turnId === evTurnId);
        if (exact.length === 1) {
          matched = exact[0];
        }
      } else if (pool.length === 1) {
        matched = pool[0];
      }

      if (!matched || !matched.isRegularRootUser || !matched.turnId) continue;
      const state = getOrCreateOutcome(payload.deliveryAttemptId, matched.turnId);
      if (
        (payload.deliveryState !== undefined &&
          NEGATIVE_DELIVERY_STATES.has(payload.deliveryState)) ||
        (payload.deliveryEvidence !== undefined &&
          NEGATIVE_DELIVERY_EVIDENCE.has(payload.deliveryEvidence)) ||
        (payload.deliveryState === undefined &&
          payload.deliveryEvidence === undefined &&
          payload.status === "uncertain")
      ) {
        state.rejected = true;
      } else if (
        payload.deliveryState === "delivered" ||
        (payload.deliveryEvidence !== undefined &&
          CONFIRMED_DELIVERY_EVIDENCE.has(payload.deliveryEvidence))
      ) {
        state.confirmed = true;
      }
    }
  }

  // Pass 2: walk authoritative root-stream events in seq order.
  const endedTurnIds = new Set<string>();
  let activeTurnId: string | null = null;

  for (const ev of scoped) {
    if (ev.streamId !== rootStreamId) continue;
    const turnId = ev.turnId?.trim();
    if (!turnId) continue;

    const payload = ev.payload;
    if (payload.kind === "turn") {
      if (!isTurnLifecycleEvent(payload)) continue;

      if (payload.status === "started") {
        if (!endedTurnIds.has(turnId)) {
          activeTurnId = turnId;
        }
      } else if (TERMINAL_TURN_STATUSES.has(payload.status)) {
        endedTurnIds.add(turnId);
        if (activeTurnId === turnId) {
          activeTurnId = null;
        }
      }
      continue;
    }

    if (endedTurnIds.has(turnId)) continue;

    if (payload.kind === "message" && payload.role === "user") {
      if (payload.inputMode === "steer") continue;
      if (payload.deliveryAttemptId) {
        const outcome = outcomeByKey.get(`${payload.deliveryAttemptId}\u0000${turnId}`);
        if (!outcome || !outcome.confirmed || outcome.rejected) {
          continue;
        }
      } else if (
        payload.deliveryState !== undefined &&
        payload.deliveryState !== "delivered"
      ) {
        continue;
      }
      activeTurnId = turnId;
    }
  }

  return activeTurnId;
}

/**
 * Derives whether the session's current `interrupted` status came from an
 * authoritative Stop transition (`session.updated` with `status: "stopping"` and
 * `queuePaused: true`, followed by `status: "interrupted"`). Survives navigation,
 * reload, and second clients without duplicating state in SessionStore.
 */
export function hasConfirmedStop(
  session: Pick<Session, "id" | "status"> | null,
  streams: readonly Stream[],
  events: readonly StreamEvent[],
  restarting = false,
): boolean {
  if (!session || restarting || session.status !== "interrupted") {
    return false;
  }

  const rootStreamId = findCanonicalRootStreamId(streams);
  const scoped = normalizeScopedEvents(events, session.id);
  let sawStoppingWithPause = false;
  let confirmed = false;

  for (const ev of scoped) {
    const payload = ev.payload;
    if (payload.kind === "session" && payload.session) {
      if (payload.session.id !== session.id) continue;
      const status = payload.session.status;
      if (status === "stopping") {
        sawStoppingWithPause = payload.session.queuePaused === true;
        confirmed = false;
      } else if (status === "interrupted") {
        if (sawStoppingWithPause) {
          confirmed = true;
          sawStoppingWithPause = false;
        }
      } else {
        sawStoppingWithPause = false;
        confirmed = false;
      }
      continue;
    }

    if (
      rootStreamId &&
      ev.streamId === rootStreamId &&
      payload.kind === "turn" &&
      isTurnLifecycleEvent(payload) &&
      payload.status === "started"
    ) {
      sawStoppingWithPause = false;
      confirmed = false;
    }
  }

  return confirmed;
}

/**
 * Reusable guarded-steer availability resolver shared by Composer and Queue promotion.
 */
export function resolveSteerAvailability(
  input: ResolveSteerAvailabilityInput,
): SteerAvailability {
  if (
    !input.session ||
    input.restarting ||
    (input.session.status !== "running" &&
      input.session.status !== "waiting_input")
  ) {
    return {
      ok: false,
      reasonCode: "not_busy",
      reason: "Сейчас нет активного хода",
    };
  }

  if (!input.capabilities?.supportsSteer) {
    return {
      ok: false,
      reasonCode: "harness_unsupported",
      reason: "Этот исполнитель не поддерживает уточнение во время хода",
    };
  }

  if (!supportsGuardedDelivery(input.node)) {
    return {
      ok: false,
      reasonCode: "node_unsupported",
      reason: "Эта версия узла не поддерживает безопасное уточнение во время хода",
    };
  }

  const expectedTurnId =
    input.activeRootTurnId !== undefined
      ? input.activeRootTurnId
      : resolveActiveRootTurnId(
          input.session,
          input.streams,
          input.events,
          input.restarting,
        );
  if (!expectedTurnId) {
    return {
      ok: false,
      reasonCode: "turn_unconfirmed",
      reason: "Текущий ход ещё не подтверждён, уточнение пока недоступно",
    };
  }

  return { ok: true, expectedTurnId };
}
