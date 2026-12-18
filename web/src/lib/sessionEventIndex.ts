import type { StreamEvent } from "../gen/client.js";
import { normalizeScopedEvents } from "./deliveryProjection.js";

const EMPTY_EVENTS: readonly StreamEvent[] = Object.freeze([]);

export interface SessionEventIndexAppendResult {
  readonly appendedCount: number;
  readonly touchedStreamIds: ReadonlySet<string>;
  readonly controlTouchedStreamIds: ReadonlySet<string>;
  readonly planTouchedStreamIds: ReadonlySet<string>;
  readonly globalDeliveryTouched: boolean;
  readonly sessionEventsTouched: boolean;
  readonly usageTouched: boolean;
  readonly handoffTouched: boolean;
  readonly childOutcomesTouched: boolean;
  readonly dialogTouched: boolean;
  readonly uncertainTouched: boolean;
}

interface CachedStreamSlice {
  readonly key: string;
  readonly events: readonly StreamEvent[];
  readonly lastSeq: number;
  readonly ownLen: number;
  readonly childLen: number;
  readonly globalLen: number;
  readonly sessionLen: number;
}

function isTurnDeliveryReceipt(
  payload: Extract<StreamEvent["payload"], { kind: "turn" }>,
): boolean {
  return (
    payload.deliveryAttemptId !== undefined ||
    payload.deliveryState !== undefined ||
    payload.deliveryEvidence !== undefined
  );
}

function mergeTwoSortedUniqueBySeq(
  a: readonly StreamEvent[],
  b: readonly StreamEvent[],
): StreamEvent[] {
  const out: StreamEvent[] = [];
  let i = 0;
  let j = 0;
  let lastSeq = -Infinity;

  while (i < a.length && j < b.length) {
    const evA = a[i];
    const evB = b[j];
    let next: StreamEvent;
    if (evA.seq < evB.seq) {
      next = evA;
      i += 1;
    } else if (evB.seq < evA.seq) {
      next = evB;
      j += 1;
    } else {
      next = evA;
      i += 1;
      j += 1;
    }
    if (next.seq > lastSeq) {
      out.push(next);
      lastSeq = next.seq;
    }
  }
  while (i < a.length) {
    const next = a[i++];
    if (next.seq > lastSeq) {
      out.push(next);
      lastSeq = next.seq;
    }
  }
  while (j < b.length) {
    const next = b[j++];
    if (next.seq > lastSeq) {
      out.push(next);
      lastSeq = next.seq;
    }
  }
  return out;
}

function mergeSortedUniqueBySeq(
  lists: readonly (readonly StreamEvent[])[],
): readonly StreamEvent[] {
  const nonEmpty = lists.filter((list) => list.length > 0);
  if (nonEmpty.length === 0) return EMPTY_EVENTS;
  if (nonEmpty.length === 1) return nonEmpty[0];
  let acc = mergeTwoSortedUniqueBySeq(nonEmpty[0], nonEmpty[1]);
  for (let idx = 2; idx < nonEmpty.length; idx += 1) {
    acc = mergeTwoSortedUniqueBySeq(acc, nonEmpty[idx]);
  }
  return acc;
}

/**
 * Incrementally partitions session events by stream and kind in O(incoming)
 * time so stream projections, subagent summaries, usage metrics, and dialog
 * reconciliation avoid rescanning the entire multi-stream history on every
 * incoming WebSocket frame.
 */
export class SessionEventIndex {
  private sessionId: string | undefined;
  private lastSeq = -Infinity;

  private readonly streamEvents = new Map<string, StreamEvent[]>();
  private readonly streamVersions = new Map<string, number>();
  private readonly streamControlVersions = new Map<string, number>();
  private readonly streamPlanVersions = new Map<string, number>();
  private readonly streamInlineUserDeltaOpen = new Set<string>();
  private readonly streamLatestPlanTurnId = new Map<string, string>();
  private readonly streamsWithUserMessages = new Set<string>();
  private readonly childStreamEventsByParent = new Map<string, StreamEvent[]>();
  private readonly streamsWithDeliveryAttempts = new Set<string>();
  private readonly uncertainTurnIds = new Set<string>();
  private resetEpoch = 0;

  private globalDeliveryEvents: StreamEvent[] = [];
  private hasStreamlessReceipt = false;
  private sessionEvents: StreamEvent[] = [];
  private usageTurnEvents: StreamEvent[] = [];
  private handoffEvents: StreamEvent[] = [];
  private childOutcomeEvents: StreamEvent[] = [];
  private dialogEvents: StreamEvent[] = [];

  private globalDeliveryVersion = 0;
  private sessionEventsVersion = 0;
  private usageVersion = 0;
  private handoffVersion = 0;
  private childOutcomesVersion = 0;
  private dialogVersion = 0;
  private uncertainVersion = 0;

  private readonly relevantCache = new Map<string, CachedStreamSlice>();
  private sessionSnapshot: readonly StreamEvent[] | null = null;
  private usageSnapshot: readonly StreamEvent[] | null = null;
  private handoffSnapshot: readonly StreamEvent[] | null = null;
  private childOutcomesSnapshot: readonly StreamEvent[] | null = null;
  private dialogSnapshot: readonly StreamEvent[] | null = null;

  reset(events: readonly StreamEvent[], sessionId?: string): void {
    this.resetEpoch += 1;
    this.sessionId = sessionId;
    this.lastSeq = -Infinity;
    this.streamEvents.clear();
    this.streamVersions.clear();
    this.streamControlVersions.clear();
    this.streamPlanVersions.clear();
    this.streamInlineUserDeltaOpen.clear();
    this.streamLatestPlanTurnId.clear();
    this.streamsWithUserMessages.clear();
    this.childStreamEventsByParent.clear();
    this.streamsWithDeliveryAttempts.clear();
    this.uncertainTurnIds.clear();
    this.globalDeliveryEvents = [];
    this.hasStreamlessReceipt = false;
    this.sessionEvents = [];
    this.usageTurnEvents = [];
    this.handoffEvents = [];
    this.childOutcomeEvents = [];
    this.dialogEvents = [];
    this.relevantCache.clear();
    this.sessionSnapshot = null;
    this.usageSnapshot = null;
    this.handoffSnapshot = null;
    this.childOutcomesSnapshot = null;
    this.dialogSnapshot = null;

    this.globalDeliveryVersion += 1;
    this.sessionEventsVersion += 1;
    this.usageVersion += 1;
    this.handoffVersion += 1;
    this.childOutcomesVersion += 1;
    this.dialogVersion += 1;
    this.uncertainVersion += 1;

    if (events.length === 0) return;
    const scoped = normalizeScopedEvents(events, sessionId);
    for (const ev of scoped) {
      this.ingestEvent(ev, null);
    }
  }

  append(incoming: readonly StreamEvent[]): SessionEventIndexAppendResult {
    const touchedStreamIds = new Set<string>();
    const controlTouchedStreamIds = new Set<string>();
    const planTouchedStreamIds = new Set<string>();
    const flags = {
      appendedCount: 0,
      globalDeliveryTouched: false,
      sessionEventsTouched: false,
      usageTouched: false,
      handoffTouched: false,
      childOutcomesTouched: false,
      dialogTouched: false,
      uncertainTouched: false,
    };

    for (const ev of incoming) {
      if (this.sessionId && ev.sessionId !== this.sessionId) continue;
      if (ev.seq <= this.lastSeq) continue;
      this.ingestEvent(ev, {
        touchedStreamIds,
        controlTouchedStreamIds,
        planTouchedStreamIds,
        flags,
      });
    }

    if (flags.globalDeliveryTouched) {
      this.globalDeliveryVersion += 1;
    }
    if (flags.sessionEventsTouched) {
      this.sessionEventsVersion += 1;
      this.sessionSnapshot = null;
    }
    if (flags.usageTouched) {
      this.usageVersion += 1;
      this.usageSnapshot = null;
    }
    if (flags.handoffTouched) {
      this.handoffVersion += 1;
      this.handoffSnapshot = null;
    }
    if (flags.childOutcomesTouched) {
      this.childOutcomesVersion += 1;
      this.childOutcomesSnapshot = null;
    }
    if (flags.dialogTouched) {
      this.dialogVersion += 1;
      this.dialogSnapshot = null;
    }
    if (flags.uncertainTouched) {
      this.uncertainVersion += 1;
    }

    return {
      appendedCount: flags.appendedCount,
      touchedStreamIds,
      controlTouchedStreamIds,
      planTouchedStreamIds,
      globalDeliveryTouched: flags.globalDeliveryTouched,
      sessionEventsTouched: flags.sessionEventsTouched,
      usageTouched: flags.usageTouched,
      handoffTouched: flags.handoffTouched,
      childOutcomesTouched: flags.childOutcomesTouched,
      dialogTouched: flags.dialogTouched,
      uncertainTouched: flags.uncertainTouched,
    };
  }

  getResetEpoch(): number {
    return this.resetEpoch;
  }

  getStreamVersion(streamId: string): number {
    return this.streamVersions.get(streamId) ?? 0;
  }

  getStreamControlVersion(streamId: string): number {
    return this.streamControlVersions.get(streamId) ?? 0;
  }

  getStreamPlanVersion(streamId: string): number {
    return this.streamPlanVersions.get(streamId) ?? 0;
  }

  streamHasUserMessages(streamId: string): boolean {
    return this.streamsWithUserMessages.has(streamId) || this.hasStreamlessReceipt;
  }

  streamHasSyntheticChildLaunches(streamId: string): boolean {
    const list = this.childStreamEventsByParent.get(streamId);
    return list !== undefined && list.length > 0;
  }

  getGlobalDeliveryVersion(): number {
    return this.globalDeliveryVersion;
  }

  getSessionEventsVersion(): number {
    return this.sessionEventsVersion;
  }

  getUsageVersion(): number {
    return this.usageVersion;
  }

  getHandoffVersion(): number {
    return this.handoffVersion;
  }

  getChildOutcomesVersion(): number {
    return this.childOutcomesVersion;
  }

  getDialogVersion(): number {
    return this.dialogVersion;
  }

  getUncertainVersion(): number {
    return this.uncertainVersion;
  }

  /**
   * Returns the exact seq-ordered subset of session events needed to project
   * `streamId` identically to scanning the full session event array.
   */
  getStreamRelevantEvents(
    streamId: string,
    includeSessionEvents = false,
  ): readonly StreamEvent[] {
    if (!streamId) return EMPTY_EVENTS;
    const own = this.streamEvents.get(streamId) ?? EMPTY_EVENTS;
    const childLaunches = this.childStreamEventsByParent.get(streamId) ?? EMPTY_EVENTS;
    const needsGlobalDelivery =
      this.globalDeliveryEvents.length > 0 &&
      (this.streamsWithDeliveryAttempts.has(streamId) || this.hasStreamlessReceipt);
    const global = needsGlobalDelivery ? this.globalDeliveryEvents : EMPTY_EVENTS;
    const needsSessionEvents = includeSessionEvents && this.sessionEvents.length > 0;
    const session = needsSessionEvents ? this.sessionEvents : EMPTY_EVENTS;

    const cacheKey = `${streamId}\u0000${includeSessionEvents ? "1" : "0"}`;
    const versionKey = `${this.streamVersions.get(streamId) ?? 0}:${
      needsGlobalDelivery ? this.globalDeliveryVersion : 0
    }:${needsSessionEvents ? this.sessionEventsVersion : 0}`;
    const cached = this.relevantCache.get(cacheKey);
    if (cached && cached.key === versionKey) {
      return cached.events;
    }

    if (
      cached &&
      own.length >= cached.ownLen &&
      childLaunches.length >= cached.childLen &&
      global.length >= cached.globalLen &&
      session.length >= cached.sessionLen
    ) {
      const canAppendTail =
        (own.length === cached.ownLen || own[cached.ownLen].seq > cached.lastSeq) &&
        (childLaunches.length === cached.childLen ||
          childLaunches[cached.childLen].seq > cached.lastSeq) &&
        (global.length === cached.globalLen ||
          global[cached.globalLen].seq > cached.lastSeq) &&
        (session.length === cached.sessionLen ||
          session[cached.sessionLen].seq > cached.lastSeq);

      if (canAppendTail) {
        const tails: (readonly StreamEvent[])[] = [];
        if (own.length > cached.ownLen) tails.push(own.slice(cached.ownLen));
        if (childLaunches.length > cached.childLen) {
          tails.push(childLaunches.slice(cached.childLen));
        }
        if (global.length > cached.globalLen) tails.push(global.slice(cached.globalLen));
        if (session.length > cached.sessionLen) {
          tails.push(session.slice(cached.sessionLen));
        }

        const snapshot =
          tails.length === 0
            ? cached.events
            : (() => {
                const mergedTail =
                  tails.length === 1 ? tails[0] : mergeSortedUniqueBySeq(tails);
                return cached.events.length === 0
                  ? mergedTail
                  : cached.events.concat(mergedTail);
              })();
        const lastSeq =
          snapshot.length > 0 ? snapshot[snapshot.length - 1].seq : -Infinity;
        this.relevantCache.set(cacheKey, {
          key: versionKey,
          events: snapshot,
          lastSeq,
          ownLen: own.length,
          childLen: childLaunches.length,
          globalLen: global.length,
          sessionLen: session.length,
        });
        return snapshot;
      }
    }

    let snapshot: readonly StreamEvent[];
    if (
      childLaunches.length === 0 &&
      !needsGlobalDelivery &&
      !needsSessionEvents
    ) {
      snapshot = own.length === 0 ? EMPTY_EVENTS : own.slice();
    } else {
      const lists: (readonly StreamEvent[])[] = [own];
      if (childLaunches.length > 0) lists.push(childLaunches);
      if (needsGlobalDelivery) lists.push(global);
      if (needsSessionEvents) lists.push(session);

      const merged = mergeSortedUniqueBySeq(lists);
      snapshot =
        merged === EMPTY_EVENTS
          ? EMPTY_EVENTS
          : merged === own ||
              merged === childLaunches ||
              merged === global ||
              merged === session
            ? merged.slice()
            : merged;
    }

    const lastSeq = snapshot.length > 0 ? snapshot[snapshot.length - 1].seq : -Infinity;
    this.relevantCache.set(cacheKey, {
      key: versionKey,
      events: snapshot,
      lastSeq,
      ownLen: own.length,
      childLen: childLaunches.length,
      globalLen: global.length,
      sessionLen: session.length,
    });
    return snapshot;
  }

  getSessionEvents(): readonly StreamEvent[] {
    if (this.sessionSnapshot === null) {
      this.sessionSnapshot =
        this.sessionEvents.length === 0 ? EMPTY_EVENTS : this.sessionEvents.slice();
    }
    return this.sessionSnapshot;
  }

  getUsageTurnEvents(): readonly StreamEvent[] {
    if (this.usageSnapshot === null) {
      this.usageSnapshot =
        this.usageTurnEvents.length === 0
          ? EMPTY_EVENTS
          : this.usageTurnEvents.slice();
    }
    return this.usageSnapshot;
  }

  getHandoffEvents(): readonly StreamEvent[] {
    if (this.handoffSnapshot === null) {
      this.handoffSnapshot =
        this.handoffEvents.length === 0
          ? EMPTY_EVENTS
          : this.handoffEvents.slice();
    }
    return this.handoffSnapshot;
  }

  getChildOutcomeEvents(): readonly StreamEvent[] {
    if (this.childOutcomesSnapshot === null) {
      this.childOutcomesSnapshot =
        this.childOutcomeEvents.length === 0
          ? EMPTY_EVENTS
          : this.childOutcomeEvents.slice();
    }
    return this.childOutcomesSnapshot;
  }

  getDialogEvents(): readonly StreamEvent[] {
    if (this.dialogSnapshot === null) {
      this.dialogSnapshot =
        this.dialogEvents.length === 0 ? EMPTY_EVENTS : this.dialogEvents.slice();
    }
    return this.dialogSnapshot;
  }

  hasUncertainTurn(turnId: string): boolean {
    return this.uncertainTurnIds.has(turnId);
  }

  private bumpStreamVersion(
    streamId: string,
    touchedStreamIds: Set<string> | null,
  ): void {
    this.streamVersions.set(streamId, (this.streamVersions.get(streamId) ?? 0) + 1);
    touchedStreamIds?.add(streamId);
  }

  private ingestEvent(
    ev: StreamEvent,
    tracker: {
      readonly touchedStreamIds: Set<string>;
      readonly controlTouchedStreamIds: Set<string>;
      readonly planTouchedStreamIds: Set<string>;
      readonly flags: {
        appendedCount: number;
        globalDeliveryTouched: boolean;
        sessionEventsTouched: boolean;
        usageTouched: boolean;
        handoffTouched: boolean;
        childOutcomesTouched: boolean;
        dialogTouched: boolean;
        uncertainTouched: boolean;
      };
    } | null,
  ): void {
    this.lastSeq = ev.seq;
    if (tracker) {
      tracker.flags.appendedCount += 1;
    }

    const payload = ev.payload;

    if (ev.streamId) {
      let list = this.streamEvents.get(ev.streamId);
      if (!list) {
        list = [];
        this.streamEvents.set(ev.streamId, list);
      }
      list.push(ev);
      this.bumpStreamVersion(ev.streamId, tracker?.touchedStreamIds ?? null);

      // Track whether this event can affect stream control state (deliveries,
      // activeRootTurnId, confirmedStop) or plan state (plan events / turn switches).
      let touchesControl = false;
      if (payload.kind === "turn") {
        touchesControl = true;
      } else if (payload.kind === "message" && payload.role === "user") {
        touchesControl = true;
        this.streamsWithUserMessages.add(ev.streamId);
        if (!payload.deliveryAttemptId && payload.delta) {
          this.streamInlineUserDeltaOpen.add(ev.streamId);
        } else {
          this.streamInlineUserDeltaOpen.delete(ev.streamId);
        }
      } else if (
        this.streamInlineUserDeltaOpen.has(ev.streamId) &&
        payload.kind !== "stream" &&
        payload.kind !== "queue" &&
        payload.kind !== "session" &&
        payload.kind !== "context" &&
        payload.kind !== "handoff"
      ) {
        this.streamInlineUserDeltaOpen.delete(ev.streamId);
        touchesControl = true;
      }
      if (touchesControl) {
        this.streamControlVersions.set(
          ev.streamId,
          (this.streamControlVersions.get(ev.streamId) ?? 0) + 1,
        );
        tracker?.controlTouchedStreamIds.add(ev.streamId);
      }

      const evTurnId = ev.turnId?.trim();
      const isReceiptTurn =
        payload.kind === "turn" && isTurnDeliveryReceipt(payload);
      let touchesPlan = payload.kind === "plan";
      if (evTurnId && !isReceiptTurn) {
        const prevTurnId = this.streamLatestPlanTurnId.get(ev.streamId);
        if (prevTurnId !== evTurnId) {
          this.streamLatestPlanTurnId.set(ev.streamId, evTurnId);
          touchesPlan = true;
        }
      }
      if (touchesPlan) {
        this.streamPlanVersions.set(
          ev.streamId,
          (this.streamPlanVersions.get(ev.streamId) ?? 0) + 1,
        );
        tracker?.planTouchedStreamIds.add(ev.streamId);
      }
    }

    switch (payload.kind) {
      case "message": {
        if (payload.role === "user" && payload.deliveryAttemptId) {
          this.globalDeliveryEvents.push(ev);
          if (ev.streamId) {
            this.streamsWithDeliveryAttempts.add(ev.streamId);
          }
          if (tracker) tracker.flags.globalDeliveryTouched = true;
        }
        break;
      }

      case "turn": {
        if (
          ev.turnId &&
          (payload.status === "uncertain" ||
            payload.deliveryState === "uncertain" ||
            payload.deliveryEvidence === "uncertain")
        ) {
          if (!this.uncertainTurnIds.has(ev.turnId)) {
            this.uncertainTurnIds.add(ev.turnId);
            if (tracker) tracker.flags.uncertainTouched = true;
          }
        }
        if (ev.streamId === "" && payload.deliveryAttemptId) {
          this.globalDeliveryEvents.push(ev);
          this.hasStreamlessReceipt = true;
          if (tracker) tracker.flags.globalDeliveryTouched = true;
        }
        if (!isTurnDeliveryReceipt(payload)) {
          this.usageTurnEvents.push(ev);
          if (tracker) tracker.flags.usageTouched = true;
        }
        break;
      }

      case "context":
      case "compaction": {
        this.usageTurnEvents.push(ev);
        if (tracker) tracker.flags.usageTouched = true;
        break;
      }

      case "handoff": {
        this.usageTurnEvents.push(ev);
        this.handoffEvents.push(ev);
        if (tracker) {
          tracker.flags.usageTouched = true;
          tracker.flags.handoffTouched = true;
        }
        break;
      }

      case "tool_call": {
        if (payload.childOutcomes && payload.childOutcomes.length > 0) {
          this.childOutcomeEvents.push(ev);
          if (tracker) tracker.flags.childOutcomesTouched = true;
        }
        break;
      }

      case "stream": {
        const { stream } = payload;
        if (
          stream.role === "subagent" &&
          stream.id === ev.streamId &&
          stream.parentStreamId &&
          stream.parentToolCallId
        ) {
          let list = this.childStreamEventsByParent.get(stream.parentStreamId);
          if (!list) {
            list = [];
            this.childStreamEventsByParent.set(stream.parentStreamId, list);
          }
          list.push(ev);
          this.bumpStreamVersion(
            stream.parentStreamId,
            tracker?.touchedStreamIds ?? null,
          );
        }
        break;
      }

      case "session": {
        this.sessionEvents.push(ev);
        if (tracker) tracker.flags.sessionEventsTouched = true;
        break;
      }

      case "queue": {
        if (ev.streamId === "") {
          this.sessionEvents.push(ev);
          if (tracker) tracker.flags.sessionEventsTouched = true;
        }
        break;
      }

      case "dialog": {
        this.dialogEvents.push(ev);
        if (tracker) tracker.flags.dialogTouched = true;
        break;
      }
    }
  }
}
