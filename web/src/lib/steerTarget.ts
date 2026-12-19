import type {
  Capabilities,
  Session,
  Stream,
  StreamEvent,
} from "../gen/client.js";
import {
  indexStreamDeliveries,
  isDeliveryConfirmedForTurnStart,
  normalizeScopedEvents,
  type PreparedStreamHistory,
} from "./deliveryProjection.js";

export interface RootStreamProjection {
  readonly rootStreamId: string | null;
  readonly scopedEvents: readonly StreamEvent[];
  readonly prepared: PreparedStreamHistory | null;
  readonly activeRootTurnId: string | null;
  readonly confirmedStop: boolean;
}

export type SteerUnavailableReasonCode =
  | "not_busy"
  | "harness_unsupported"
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
  readonly capabilities: Pick<Capabilities, "supportsSteer"> | undefined;
  readonly analysisOnly?: boolean;
  readonly restarting?: boolean;
  readonly activeRootTurnId: string | null;
}

export type ClarificationTarget =
  | { readonly kind: "steer"; readonly expectedTurnId: string }
  | {
      readonly kind: "queue_only";
      readonly reason: string;
      readonly activeTurnId?: string | null;
    }
  | { readonly kind: "send" };

const TERMINAL_TURN_STATUSES: ReadonlySet<string> = new Set([
  "completed",
  "failed",
  "interrupted",
  "uncertain",
]);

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
 * Projects the current root stream snapshot in a single normalization and
 * delivery-indexing pass (no stateful cache). Computes both the active root
 * turnId and confirmed-stop status while preserving strict canonical-root
 * checks, delivery ambiguity checks, and registration ordering.
 */
export function projectRootStreamState(
  session: Pick<Session, "id" | "status"> | null,
  streams: readonly Stream[],
  events: readonly StreamEvent[],
  restarting = false,
): RootStreamProjection {
  if (!session) {
    return {
      rootStreamId: null,
      scopedEvents: [],
      prepared: null,
      activeRootTurnId: null,
      confirmedStop: false,
    };
  }

  const rootStreamId = findCanonicalRootStreamId(streams);
  const scopedEvents = normalizeScopedEvents(events, session.id);
  const deliveries = rootStreamId
    ? indexStreamDeliveries(scopedEvents, rootStreamId)
    : null;
  const prepared: PreparedStreamHistory | null =
    rootStreamId && deliveries
      ? {
          sessionId: session.id,
          streamId: rootStreamId,
          scopedEvents,
          deliveries,
        }
      : null;

  const canHaveActiveTurn =
    !restarting &&
    rootStreamId !== null &&
    deliveries !== null &&
    (session.status === "running" || session.status === "waiting_input");
  const canHaveConfirmedStop = !restarting && session.status === "interrupted";

  if (!canHaveActiveTurn && !canHaveConfirmedStop) {
    return {
      rootStreamId,
      scopedEvents,
      prepared,
      activeRootTurnId: null,
      confirmedStop: false,
    };
  }

  const endedTurnIds = new Set<string>();
  let activeTurnId: string | null = null;
  let sawStoppingWithPause = false;
  let confirmedStop = false;

  for (const ev of scopedEvents) {
    const payload = ev.payload;

    if (canHaveConfirmedStop) {
      if (payload.kind === "session" && payload.session) {
        if (payload.session.id === session.id) {
          const status = payload.session.status;
          if (status === "stopping") {
            sawStoppingWithPause = payload.session.queuePaused === true;
            confirmedStop = false;
          } else if (status === "interrupted") {
            if (sawStoppingWithPause) {
              confirmedStop = true;
              sawStoppingWithPause = false;
            }
          } else {
            sawStoppingWithPause = false;
            confirmedStop = false;
          }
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
        confirmedStop = false;
      }
    }

    if (!canHaveActiveTurn || !deliveries || ev.streamId !== rootStreamId) {
      continue;
    }

    const turnId = ev.turnId?.trim();
    if (!turnId) continue;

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
        const attempt = deliveries.byInitialSeq.get(ev.seq);
        if (
          !attempt ||
          !attempt.hasExplicitTurnId ||
          attempt.turnId !== turnId ||
          attempt.delivery.inputMode === "steer" ||
          !isDeliveryConfirmedForTurnStart(attempt.delivery)
        ) {
          continue;
        }
      } else {
        if (deliveries.mergedInlineSeqs.has(ev.seq)) {
          continue;
        }
        const inlineDelivery = deliveries.inlineByInitialSeq.get(ev.seq);
        if (inlineDelivery) {
          if (inlineDelivery.inputMode === "steer") continue;
          if (
            (inlineDelivery.receiptState !== undefined ||
              inlineDelivery.isProblem) &&
            !isDeliveryConfirmedForTurnStart(inlineDelivery)
          ) {
            continue;
          }
        }
      }
      activeTurnId = turnId;
    }
  }

  return {
    rootStreamId,
    scopedEvents,
    prepared,
    activeRootTurnId: activeTurnId,
    confirmedStop,
  };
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
  return projectRootStreamState(session, streams, events, restarting)
    .activeRootTurnId;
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
  return projectRootStreamState(session, streams, events, restarting)
    .confirmedStop;
}

/**
 * Reusable guarded-steer availability resolver shared by Composer, Queue
 * promotion, and closed-question clarification delivery.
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

  if (input.analysisOnly) {
    return {
      ok: false,
      reasonCode: "harness_unsupported",
      reason: "В режиме «Только анализ» уточнение во время хода недоступно",
    };
  }

  if (!input.capabilities?.supportsSteer) {
    return {
      ok: false,
      reasonCode: "harness_unsupported",
      reason: "Этот исполнитель не поддерживает уточнение во время хода",
    };
  }

  const expectedTurnId = input.activeRootTurnId?.trim();
  if (!expectedTurnId) {
    return {
      ok: false,
      reasonCode: "turn_unconfirmed",
      reason: "Текущий ход ещё не подтверждён, уточнение пока недоступно",
    };
  }

  return { ok: true, expectedTurnId };
}

/**
 * Resolves the explicit delivery target for a separate clarification on an
 * uncertain/closed question without silently substituting queue for steer.
 */
export function resolveClarificationTarget(
  input: ResolveSteerAvailabilityInput,
): ClarificationTarget {
  const { session, restarting } = input;
  const isBusy =
    session !== null &&
    (Boolean(restarting) ||
      session.status === "running" ||
      session.status === "stopping" ||
      session.status === "waiting_input");
  if (!isBusy) {
    return { kind: "send" };
  }
  const steer = resolveSteerAvailability(input);
  if (steer.ok) {
    return { kind: "steer", expectedTurnId: steer.expectedTurnId };
  }
  const activeTurnId = input.activeRootTurnId?.trim() || null;
  return activeTurnId
    ? { kind: "queue_only", reason: steer.reason, activeTurnId }
    : { kind: "queue_only", reason: steer.reason };
}
