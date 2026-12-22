import { SvelteMap, SvelteSet } from "svelte/reactivity";
import type {
  Dialog,
  ErrorCode,
  NodeCursor,
  ProjectRef,
  QueuedMessage,
  ResyncReason,
  Schemas,
  Session,
  Stream,
  StreamEvent,
  ToolCallDetails,
  WorkspaceDiff,
  WorkspaceView,
  WSClientFrame,
  WSServerFrame,
} from "../gen/client.js";
import type { SessionMutationResult, ZavodApi } from "../lib/api.js";
import {
  collectChildOutcomes,
  resolveChildRunSummary,
  type ChildOutcomeRecord,
  type ChildRunSummary,
} from "../lib/childVerdict.js";
import {
  EMPTY_STREAM_DELIVERY_INDEX,
  type PreparedStreamHistory,
} from "../lib/deliveryProjection.js";
import { computeServerClockOffsetMs } from "../lib/serverClock.js";
import {
  SessionControlOps,
  type RestartOpState,
  type RestartPhase,
  type StopOpState,
  type StopPhase,
} from "../lib/sessionControlOps.svelte.js";
import { SessionEventIndex } from "../lib/sessionEventIndex.js";
import { sessionAddressKey } from "../lib/sessionList.js";
import {
  hasConfirmedStop,
  projectRootStreamState,
  type RootStreamProjection,
} from "../lib/steerTarget.js";
import { uuidv7 } from "../lib/uuidv7.js";
import type { ToolDetailsLoader, ToolDetailsRequest } from "../lib/toolDetailsContext.js";
import {
  projectStreamPlan,
  projectStreamTurnsIncremental,
  type IncrementalTurnsState,
  type XRayPlan,
  type XRayTurn,
} from "../lib/xray.js";

export type { RestartOpState, RestartPhase, StopOpState, StopPhase };

const MAX_OFFLINE_SNAPSHOTS = 10;
const MAX_TOOL_DETAILS_CACHE = 256;

export interface ReadOnlyOfflineSnapshot {
  readonly nodeId: string;
  readonly sessionId: string;
  readonly nodeEpoch: string;
  readonly seq: number;
  readonly savedAtMs: number;
  readonly session: Session;
  readonly streams: readonly Stream[];
  readonly events: readonly StreamEvent[];
  readonly queue: readonly QueuedMessage[];
  readonly dialogs: readonly Dialog[];
  readonly projects: readonly ProjectRef[];
  readonly sandboxRestartRequired: boolean;
}

type SessionHistoryFrame = Schemas["SessionHistoryFrame"];

function historyPreviewEvents(frame: SessionHistoryFrame): readonly StreamEvent[] | undefined {
  const events = frame.previewEvents;
  if (!events?.length) return;
  const streamId = events[0]?.streamId;
  let seq = frame.baseSeq;
  for (const event of events) {
    if (!streamId || event.streamId !== streamId || event.sessionId !== frame.sessionId ||
        event.seq <= seq || event.seq > frame.seq) return;
    seq = event.seq;
  }
  return events;
}

interface SessionHistoryAssembly {
  previewEvents?: readonly StreamEvent[];
  nextIndex: number;
  nodeEpoch: string;
  baseSeq: number;
  seq: number;
  lastEventSeq: number;
  session: Session;
  streams: Stream[];
  events: StreamEvent[];
  queue: QueuedMessage[];
  dialogs: Dialog[];
  projects: ProjectRef[];
}

export interface SessionTransport {
  send(frame: WSClientFrame): boolean;
  readonly status?: string;
}

function sortQueue(items: QueuedMessage[]): QueuedMessage[] {
  return [...items].sort((a, b) => a.position - b.position);
}

/**
 * Active session store with independent per-(nodeId, sessionId) cursor and strict
 * `activeSubId` filtering. Immediately drops late frames from older subscriptions
 * and handles `session.resync_required` (including `node_reconnected`) automatically
 * without reloading the page.
 */
export class SessionStore {
  activeNodeId = $state<string | null>(null);
  activeSessionId = $state<string | null>(null);
  activeSubId = $state<string | null>(null);
  private generation = $state(0);

  sessionCursor = $state<Record<string, Record<string, NodeCursor>>>({});

  session = $state.raw<Session | null>(null);
  streams = $state.raw<Stream[]>([]);
  private _events = $state.raw<StreamEvent[]>([]);
  queue = $state.raw<QueuedMessage[]>([]);

  get events(): StreamEvent[] {
    return this._events;
  }

  set events(next: StreamEvent[]) {
    this._events = next;
    this.resetEventIndex(
      next,
      this.activeSessionId ?? this.session?.id ?? undefined,
    );
  }
  dialogs = $state.raw<Dialog[]>([]);
  projects = $state.raw<ProjectRef[]>([]);
  sandboxRestartRequired = $state(false);

  loading = $state(false);
  resyncing = $state(false);
  lastResyncReason = $state<ResyncReason | null>(null);
  subscriptionError = $state<ErrorCode | "connection_unavailable" | null>(null);

  selectedSubagentStreamId = $state<string | null>(null);
  workspaceRevision = $state(0);
  snapshotRevision = $state(0);
  snapshotAddressKey = $state<string | null>(null);
  /**
   * Read-only cached snapshot hydrated when revisiting a previously viewed
   * session on an offline node. Kept strictly separate from live `session` so
   * write permissions, live indicators, dialogs, and file access are never
   * restored from cached offline state.
   */
  offlineSnapshot = $state<ReadOnlyOfflineSnapshot | null>(null);
  private serverTimeOffsets = $state<Record<string, number>>({});

  readonly controlOps: SessionControlOps;
  private readonly transport: SessionTransport;
  private readonly api?: ZavodApi;
  private readonly generateSubId: () => string;
  private readonly onSessionNotFound?: (nodeId: string, sessionId: string) => void;
  private readonly now: () => number;
  private readonly offlineSnapshots = new SvelteMap<string, ReadOnlyOfflineSnapshot>();
  private readonly manualRegeneratingTokens = new SvelteMap<string, number>();
  private readonly serverTitleGeneratingKeys = new SvelteSet<string>();
  private readonly lastObservedTitles = new SvelteMap<string, string>();
  private nextManualRegenToken = 0;
  private readonly eventIndex = new SessionEventIndex();
  private readonly streamVersions = new SvelteMap<string, number>();
  private readonly streamControlVersions = new SvelteMap<string, number>();
  private readonly streamPlanVersions = new SvelteMap<string, number>();
  private childSummaryCache: Record<
    string,
    { key: string; summary: ChildRunSummary }
  > = Object.create(null);
  private childTurnsCache: Record<string, IncrementalTurnsState> = Object.create(null);
  private rootTurnsCache: IncrementalTurnsState | null = null;
  private indexResetVersion = $state(0);
  private globalDeliveryVersion = $state(0);
  private sessionEventsVersion = $state(0);
  private usageVersion = $state(0);
  private handoffVersion = $state(0);
  private childOutcomesVersion = $state(0);
  private dialogVersion = $state(0);
  private uncertainVersion = $state(0);
  private history = $state.raw<SessionHistoryAssembly | null>(null);
  private pendingResumeSnapshot: ReadOnlyOfflineSnapshot | null = null;
  private activeRequestAbort: AbortController | null = null;
  private readonly toolDetailsCache = new SvelteMap<string, ToolCallDetails>();
  // eslint-disable-next-line svelte/prefer-svelte-reactivity -- non-reactive internal promise deduplication map
  private readonly toolDetailsInFlight = new Map<string, Promise<ToolCallDetails | null>>();
  private toolDetailsEpoch = $state(0);

  readonly toolDetailsLoader: ToolDetailsLoader = {
    getVersion: () => this.toolDetailsEpoch,
    getCached: (req) => this.getCachedToolCallDetails(req),
    load: (req) => this.loadToolCallDetails(req),
  };

  constructor(
    transport: SessionTransport,
    api?: ZavodApi,
    generateSubId: () => string = uuidv7,
    onSessionNotFound?: (nodeId: string, sessionId: string) => void,
    onSessionRestarted?: (nodeId: string, sessionId: string) => void,
    now: () => number = Date.now,
  ) {
    this.transport = transport;
    this.api = api;
    this.generateSubId = generateSubId;
    this.onSessionNotFound = onSessionNotFound;
    this.now = now;
    this.controlOps = new SessionControlOps({
      api,
      onSessionRestarted,
    });
  }

  stopState = $derived.by<Readonly<StopOpState>>(() =>
    this.controlOps.getStopState(this.activeNodeId, this.activeSessionId),
  );

  restartState = $derived.by<Readonly<RestartOpState>>(() =>
    this.controlOps.getRestartState(this.activeNodeId, this.activeSessionId),
  );

  stopPhase = $derived<StopPhase>(this.stopState.phase);
  stopError = $derived<string | null>(this.stopState.error);
  stopping = $derived<boolean>(this.stopState.phase === "requesting");
  restartPhase = $derived<RestartPhase>(this.restartState.phase);
  restarting = $derived<boolean>(this.restartState.phase === "requesting");
  restartError = $derived<string | null>(this.restartState.error);

  rootStream = $derived.by<Stream | null>(() => {
    return this.streams.find((s) => s.role === "root") ?? this.streams[0] ?? null;
  });

  subagentStreams = $derived.by<Stream[]>(() => {
    return this.streams.filter((s) => s.role === "subagent");
  });

  pendingSubagentDialogStreams = $derived.by<Stream[]>(() => {
    return this.subagentStreams.filter(
      (s) => s.status === "running" && s.hasPendingDialog === true,
    );
  });

  openDialogs = $derived.by<Dialog[]>(() => {
    return this.dialogs.filter(
      (d) =>
        d.state === "pending" ||
        d.state === "answering" ||
        d.state === "uncertain" ||
        d.state === "failed",
    );
  });

  rootRelevantEvents = $derived.by<readonly StreamEvent[]>(() => {
    void this.indexResetVersion;
    void this.globalDeliveryVersion;
    void this.sessionEventsVersion;
    const rootId = this.rootStream?.id;
    if (!rootId) {
      return this.eventIndex.getSessionEvents();
    }
    void this.streamVersions.get(rootId);
    return this.eventIndex.getStreamRelevantEvents(rootId, true);
  });

  usageTurnEvents = $derived.by<readonly StreamEvent[]>(() => {
    void this.indexResetVersion;
    void this.usageVersion;
    return this.eventIndex.getUsageTurnEvents();
  });

  handoffEvents = $derived.by<readonly StreamEvent[]>(() => {
    void this.indexResetVersion;
    void this.handoffVersion;
    return this.eventIndex.getHandoffEvents();
  });

  childOutcomeEvents = $derived.by<readonly StreamEvent[]>(() => {
    void this.indexResetVersion;
    void this.childOutcomesVersion;
    return this.eventIndex.getChildOutcomeEvents();
  });

  childOutcomesMap = $derived<ReadonlyMap<string, ChildOutcomeRecord>>(
    collectChildOutcomes(
      this.childOutcomeEvents,
      this.activeSessionId ?? undefined,
    ),
  );

  dialogEvents = $derived.by<readonly StreamEvent[]>(() => {
    void this.indexResetVersion;
    void this.dialogVersion;
    return this.eventIndex.getDialogEvents();
  });

  /**
   * True only for active unresolved uncertainty in the live session (an
   * uncertain item still in the queue or an uncertain event on the currently
   * running root turn). Historical uncertain turns already display their own
   * inline delivery notices in the feed and never pin a permanent top banner.
   */
  hasActiveUncertain = $derived.by<boolean>(() => {
    if (this.queue.some((q) => q.state === "uncertain")) return true;
    const status = this.session?.status;
    if (
      status !== "running" &&
      status !== "waiting_input" &&
      status !== "stopping"
    ) {
      return false;
    }
    const activeTurnId = this.activeRootTurnId;
    if (!activeTurnId) return false;
    void this.indexResetVersion;
    void this.uncertainVersion;
    return this.eventIndex.hasUncertainTurn(activeTurnId);
  });

  hasUncertain = $derived<boolean>(
    Boolean(this.session?.hasUncertain) || this.hasActiveUncertain,
  );

  isOfflineSnapshot = $derived<boolean>(this.offlineSnapshot !== null);
  offlineSnapshotAt = $derived<number | null>(
    this.offlineSnapshot?.savedAtMs ?? null,
  );

  serverTimeOffsetMs = $derived<number>(
    this.activeNodeId ? (this.serverTimeOffsets[this.activeNodeId] ?? 0) : 0,
  );

  rootHistory = $derived.by<RootStreamProjection>(() => {
    void this.indexResetVersion;
    void this.globalDeliveryVersion;
    void this.sessionEventsVersion;
    const rootId = this.rootStream?.id;
    if (rootId) {
      void this.streamControlVersions.get(rootId);
    }
    const controlEvents = rootId
      ? this.eventIndex.getStreamRelevantEvents(rootId, true)
      : this.eventIndex.getSessionEvents();
    return projectRootStreamState(
      this.session,
      this.streams,
      controlEvents,
      this.restarting,
    );
  });

  rootTurns = $derived.by<readonly XRayTurn[]>(() => {
    const root = this.rootStream;
    if (!root) {
      this.rootTurnsCache = null;
      return [];
    }
    const relevant = this.rootRelevantEvents;
    const skipSyntheticChildLaunches =
      !this.eventIndex.streamHasSyntheticChildLaunches(root.id);
    const next = projectStreamTurnsIncremental(
      this.rootTurnsCache,
      relevant,
      root.id,
      this.eventIndex.getResetEpoch(),
      {
        ...(this.activeSessionId ? { sessionId: this.activeSessionId } : {}),
        skipSyntheticChildLaunches,
      },
    );
    this.rootTurnsCache = next;
    return next.turns;
  });

  rootPlan = $derived.by<XRayPlan | null>(() => {
    void this.indexResetVersion;
    const root = this.rootStream;
    if (!root) return null;
    void this.streamPlanVersions.get(root.id);
    const relevant = this.eventIndex.getStreamRelevantEvents(root.id, false);
    return projectStreamPlan(relevant, root.id, {
      ...(this.activeSessionId ? { sessionId: this.activeSessionId } : {}),
    });
  });

  activeRootTurnId = $derived<string | null>(this.rootHistory.activeRootTurnId);

  confirmedStop = $derived<boolean>(this.rootHistory.confirmedStop);

  stopPending = $derived.by<boolean>(() => {
    return (
      this.stopping ||
      this.stopPhase === "requesting" ||
      this.stopPhase === "requested" ||
      this.session?.status === "stopping"
    );
  });

  getCursor(nodeId: string, sessionId: string): NodeCursor | undefined {
    return this.sessionCursor[nodeId]?.[sessionId];
  }

  get openGeneration(): number {
    return this.generation;
  }

  get loadingHistory(): boolean {
    return this.session === null && this.loading && this.history !== null;
  }

  // Never publish partial history as live state or use it for cursor recovery.
  get historyPreview(): readonly StreamEvent[] | undefined {
    return this.loadingHistory ? this.history?.previewEvents : undefined;
  }

  open(nodeId: string, sessionId: string): string {
    const isSameSession =
      this.activeNodeId === nodeId && this.activeSessionId === sessionId;

    if (this.activeSubId) {
      this.transport.send({
        type: "unsubscribe.session",
        subId: this.activeSubId,
      });
    }

    const nextSubId = this.generateSubId();

    if (!isSameSession) {
      this.generation += 1;
      this.resetActiveView();
    }

    this.activeNodeId = nodeId;
    this.activeSessionId = sessionId;
    this.activeSubId = nextSubId;
    this.history = null;
    this.loading = !isSameSession || this.session === null;
    this.resyncing = false;
    this.subscriptionError = null;

    let existingCursor: NodeCursor | undefined;
    if (isSameSession && this.session?.id === sessionId) {
      existingCursor = this.getCursor(nodeId, sessionId);
    } else if (!isSameSession) {
      const cached = this.offlineSnapshots.get(sessionAddressKey(nodeId, sessionId));
      const cursor = this.getCursor(nodeId, sessionId);
      if (
        cached &&
        cursor &&
        cursor.nodeEpoch === cached.nodeEpoch &&
        cursor.seq === cached.seq
      ) {
        this.pendingResumeSnapshot = cached;
        existingCursor = cursor;
      }
    }

    this.sendSubscribe(nextSubId, nodeId, sessionId, existingCursor);
    return nextSubId;
  }

  close(): void {
    this.generation += 1;
    if (this.activeSubId) {
      this.transport.send({
        type: "unsubscribe.session",
        subId: this.activeSubId,
      });
    }
    this.activeNodeId = null;
    this.activeSessionId = null;
    this.activeSubId = null;
    this.resetActiveView();
  }

  resubscribe(forceFullSnapshot = false): string | null {
    if (!this.activeNodeId || !this.activeSessionId || this.subscriptionError === "not_found") {
      return null;
    }
    const nodeId = this.activeNodeId;
    const sessionId = this.activeSessionId;

    if (this.activeSubId) {
      this.transport.send({
        type: "unsubscribe.session",
        subId: this.activeSubId,
      });
    }

    const nextSubId = this.generateSubId();
    this.activeSubId = nextSubId;
    this.history = null;
    this.subscriptionError = null;
    this.loading = this.session === null;
    this.resyncing = this.session !== null || forceFullSnapshot;

    if (forceFullSnapshot) {
      this.pendingResumeSnapshot = null;
      this.sendSubscribe(nextSubId, nodeId, sessionId, undefined);
    } else {
      const resumeMatch =
        this.pendingResumeSnapshot &&
        this.pendingResumeSnapshot.nodeId === nodeId &&
        this.pendingResumeSnapshot.sessionId === sessionId
          ? this.pendingResumeSnapshot
          : null;
      const cursor =
        this.session?.id === sessionId || resumeMatch !== null
          ? this.getCursor(nodeId, sessionId)
          : undefined;
      this.sendSubscribe(nextSubId, nodeId, sessionId, cursor);
    }

    return nextSubId;
  }

  resubscribeAddress(
    nodeId: string,
    sessionId: string,
    forceFullSnapshot = false,
  ): string | null {
    if (this.activeNodeId !== nodeId || this.activeSessionId !== sessionId) {
      return null;
    }
    return this.resubscribe(forceFullSnapshot);
  }

  handleConnectionOpen(): void {
    // Drop pre-disconnect server title-generating flags until each online node
    // delivers its fresh shell.snapshot on the new WebSocket connection.
    this.serverTitleGeneratingKeys.clear();
  }

  handleFrame(frame: WSServerFrame): void {
    if (frame.type === "shell.snapshot") {
      this.recordServerTime(frame.nodeId, frame.serverTime);
      this.purgeOfflineSnapshotsByEpoch(frame.nodeId, frame.nodeEpoch);
      const prefix = sessionAddressKey(frame.nodeId, "");
      for (const key of Array.from(this.serverTitleGeneratingKeys)) {
        if (key.startsWith(prefix)) {
          this.serverTitleGeneratingKeys.delete(key);
        }
      }
      for (const key of Array.from(this.lastObservedTitles.keys())) {
        if (key.startsWith(prefix)) {
          this.lastObservedTitles.delete(key);
        }
      }
      for (const item of frame.items) {
        const key = sessionAddressKey(frame.nodeId, item.id);
        this.lastObservedTitles.set(key, item.title);
        if (item.titleGenerating) {
          this.serverTitleGeneratingKeys.add(key);
        }
      }
      return;
    }
    if (frame.type === "shell.delta") {
      for (const removedId of frame.removedIds) {
        const key = sessionAddressKey(frame.nodeId, removedId);
        this.serverTitleGeneratingKeys.delete(key);
        this.manualRegeneratingTokens.delete(key);
        this.lastObservedTitles.delete(key);
      }
      for (const upsert of frame.upserts) {
        const key = sessionAddressKey(frame.nodeId, upsert.id);
        const prevTitle = this.lastObservedTitles.get(key);
        this.lastObservedTitles.set(key, upsert.title);
        // Never add to serverTitleGeneratingKeys from unordered shell.delta; only
        // clear early when a committed title change lands before session.title_state(false).
        if (
          upsert.titleGenerating !== true &&
          ((prevTitle !== undefined && upsert.title !== prevTitle) ||
            (this.activeNodeId === frame.nodeId &&
              this.activeSessionId === upsert.id &&
              this.session &&
              upsert.title !== this.session.title))
        ) {
          this.serverTitleGeneratingKeys.delete(key);
          this.manualRegeneratingTokens.delete(key);
        }
      }
      return;
    }
    if (frame.type === "session.title_state") {
      const key = sessionAddressKey(frame.nodeId, frame.sessionId);
      if (frame.generating) {
        this.serverTitleGeneratingKeys.add(key);
      } else {
        this.serverTitleGeneratingKeys.delete(key);
        this.manualRegeneratingTokens.delete(key);
      }
      return;
    }
    if (frame.type === "node.status") {
      if (frame.nodeEpoch) {
        this.purgeOfflineSnapshotsByEpoch(frame.nodeId, frame.nodeEpoch);
      }
      if (frame.state === "offline") {
        const prefix = sessionAddressKey(frame.nodeId, "");
        for (const key of Array.from(this.serverTitleGeneratingKeys)) {
          if (key.startsWith(prefix)) {
            this.serverTitleGeneratingKeys.delete(key);
          }
        }
        for (const key of Array.from(this.manualRegeneratingTokens.keys())) {
          if (key.startsWith(prefix)) {
            this.manualRegeneratingTokens.delete(key);
          }
        }
      }
      if (
        frame.nodeId === this.activeNodeId &&
        frame.state === "offline" &&
        this.subscriptionError !== "not_found"
      ) {
        this.setSubscriptionError("node_offline");
      }
      return;
    }
    if (
      frame.type !== "session.snapshot" &&
      frame.type !== "session.history" &&
      frame.type !== "session.events" &&
      frame.type !== "session.resync_required" &&
      frame.type !== "session.subscription_error"
    ) {
      return;
    }

    // Drop stale frames from previous subscriptions or different sessions immediately.
    if (
      frame.subId !== this.activeSubId ||
      frame.nodeId !== this.activeNodeId ||
      frame.sessionId !== this.activeSessionId
    ) {
      return;
    }

    switch (frame.type) {
      case "session.history": {
        this.acceptHistoryPage(frame);
        return;
      }

      case "session.snapshot": {
        this.recordServerTime(frame.nodeId, frame.serverTime);
        this.purgeOfflineSnapshotsByEpoch(frame.nodeId, frame.nodeEpoch);
        this.commitLoadedState({
          nodeId: frame.nodeId,
          sessionId: frame.sessionId,
          nodeEpoch: frame.nodeEpoch,
          seq: frame.seq,
          session: frame.state.session,
          streams: [...frame.state.streams],
          events: [...frame.state.events].sort((a, b) => a.seq - b.seq),
          queue: frame.state.queue,
          dialogs: [...frame.state.dialogs],
          projects: [...frame.state.projects],
          sandboxRestartRequired:
            frame.state.sandboxRestartRequired ||
            frame.state.session.sandboxRestartRequired,
        });
        return;
      }

      case "session.events": {
        if (this.history) return;
        const cursor = this.getCursor(frame.nodeId, frame.sessionId);
        if (cursor && cursor.nodeEpoch !== frame.nodeEpoch) {
          this.purgeOfflineSnapshotsByEpoch(frame.nodeId, frame.nodeEpoch);
          this.clearToolDetailsCache();
          this.lastResyncReason = "epoch_changed";
          this.resyncing = true;
          this.resubscribe(true);
          return;
        }

        const pendingResume =
          this.session === null &&
          this.pendingResumeSnapshot &&
          this.pendingResumeSnapshot.nodeId === frame.nodeId &&
          this.pendingResumeSnapshot.sessionId === frame.sessionId &&
          this.pendingResumeSnapshot.nodeEpoch === frame.nodeEpoch
            ? this.pendingResumeSnapshot
            : null;
        if (pendingResume) {
          this.commitLoadedState({
            nodeId: pendingResume.nodeId,
            sessionId: pendingResume.sessionId,
            nodeEpoch: pendingResume.nodeEpoch,
            seq: pendingResume.seq,
            session: { ...pendingResume.session },
            streams: [...pendingResume.streams],
            events: [...pendingResume.events],
            queue: [...pendingResume.queue],
            dialogs: [...pendingResume.dialogs],
            projects: [...pendingResume.projects],
            sandboxRestartRequired: pendingResume.sandboxRestartRequired,
          });
        } else if (this.session === null) {
          // Incremental resume base was invalidated mid-flight before session.events
          // arrived on a non-paged peer; request a full snapshot instead of leaving
          // the view stranded with session === null.
          this.clearCursor(frame.nodeId, frame.sessionId);
          this.resubscribe(true);
          return;
        }

        const minSeq = cursor?.seq ?? 0;
        const incoming = [...frame.events]
          .filter((ev) => ev.seq > minSeq)
          .sort((a, b) => a.seq - b.seq);

        this.loading = false;
        this.resyncing = false;
        this.subscriptionError = null;
        this.offlineSnapshot = null;
        if (incoming.length === 0) return;

        const nextEvents = [...this._events];
        let highestSeq = minSeq;
        for (const ev of incoming) {
          nextEvents.push(ev);
          this.appendEventToIndex(ev);
          this.applyEventPayload(ev, nextEvents);
          if (ev.seq > highestSeq) {
            highestSeq = ev.seq;
          }
        }
        this._events = nextEvents;
        this.setCursor(frame.nodeId, frame.sessionId, {
          nodeEpoch: frame.nodeEpoch,
          seq: highestSeq,
        });
        this.saveActiveOfflineSnapshot(frame.nodeId, frame.sessionId, frame.nodeEpoch, highestSeq);
        return;
      }

      case "session.subscription_error": {
        if (frame.code === "not_found") {
          this.transport.send({ type: "unsubscribe.session", subId: frame.subId });
          this.activeSubId = null;
          this.generation += 1;
          this.resetActiveView();
          this.clearCursor(frame.nodeId, frame.sessionId);
          this.purgeOfflineSnapshots(frame.nodeId, [frame.sessionId]);
          this.onSessionNotFound?.(frame.nodeId, frame.sessionId);
        }
        this.setSubscriptionError(frame.code);
        return;
      }

      case "session.resync_required": {
        this.lastResyncReason = frame.reason;
        if (frame.reason === "epoch_changed") {
          this.purgeOfflineSnapshots(frame.nodeId, [frame.sessionId]);
          this.clearToolDetailsCache();
        }
        if (frame.reason === "seq_gap") {
          this.clearStaleHistoryProjection(frame.nodeId, frame.sessionId);
        }
        this.resubscribe(frame.reason === "epoch_changed" || frame.reason === "seq_gap");
        return;
      }
    }
  }

  private acceptHistoryPage(frame: SessionHistoryFrame): void {
    this.recordServerTime(frame.nodeId, frame.serverTime);
    if (frame.index === 0 && !this.history && frame.session?.id === frame.sessionId &&
        !frame.done && frame.nodeEpoch && frame.seq >= frame.baseSeq && frame.baseSeq >= 0) {
      this.purgeOfflineSnapshotsByEpoch(frame.nodeId, frame.nodeEpoch);
      const cursor = this.getCursor(frame.nodeId, frame.sessionId);
      const hasResumeBase =
        this.session?.id === frame.sessionId ||
        (this.pendingResumeSnapshot !== null &&
          this.pendingResumeSnapshot.nodeId === frame.nodeId &&
          this.pendingResumeSnapshot.sessionId === frame.sessionId &&
          this.pendingResumeSnapshot.nodeEpoch === frame.nodeEpoch &&
          this.pendingResumeSnapshot.seq === frame.baseSeq);
      if (frame.baseSeq > 0 &&
          (!hasResumeBase || cursor?.nodeEpoch !== frame.nodeEpoch ||
           cursor.seq !== frame.baseSeq)) {
        this.resubscribe(true);
        return;
      }
      if (frame.baseSeq === 0 && cursor !== undefined) {
        this.clearStaleHistoryProjection(frame.nodeId, frame.sessionId);
      }
      this.history = {
        previewEvents: historyPreviewEvents(frame),
        nextIndex: 0,
        nodeEpoch: frame.nodeEpoch,
        baseSeq: frame.baseSeq,
        seq: frame.seq,
        lastEventSeq: frame.baseSeq,
        session: frame.session,
        streams: [],
        events: [],
        queue: [],
        dialogs: [],
        projects: [],
      };
    }

    const history = this.history;
    if (!history || frame.index !== history.nextIndex || (frame.index > 0 && frame.session) ||
        frame.nodeEpoch !== history.nodeEpoch || frame.seq !== history.seq ||
        frame.baseSeq !== history.baseSeq) {
      this.failHistory(frame.subId);
      return;
    }
    for (const event of frame.events ?? []) {
      if (event.sessionId !== frame.sessionId || event.seq <= history.lastEventSeq || event.seq > history.seq) {
        this.failHistory(frame.subId);
        return;
      }
      history.events.push(event);
      history.lastEventSeq = event.seq;
    }
    history.streams.push(...(frame.streams ?? []));
    history.queue.push(...(frame.queue ?? []));
    history.dialogs.push(...(frame.dialogs ?? []));
    history.projects.push(...(frame.projects ?? []));
    history.nextIndex += 1;

    if (frame.done) {
      let baseEvents: readonly StreamEvent[] = [];
      if (history.baseSeq > 0) {
        if (this.session?.id === frame.sessionId) {
          baseEvents = this.events;
        } else if (
          this.pendingResumeSnapshot !== null &&
          this.pendingResumeSnapshot.nodeId === frame.nodeId &&
          this.pendingResumeSnapshot.sessionId === frame.sessionId &&
          this.pendingResumeSnapshot.nodeEpoch === history.nodeEpoch &&
          this.pendingResumeSnapshot.seq === history.baseSeq
        ) {
          baseEvents = this.pendingResumeSnapshot.events;
        } else {
          // Pending resume base was invalidated between page 0 and done;
          // never commit a truncated delta-only history — force a full resync.
          this.clearCursor(frame.nodeId, frame.sessionId);
          this.resubscribe(true);
          return;
        }
      }
      const nextEvents =
        history.baseSeq > 0 ? baseEvents.concat(history.events) : history.events;
      this.commitLoadedState({
        nodeId: frame.nodeId,
        sessionId: frame.sessionId,
        nodeEpoch: history.nodeEpoch,
        seq: history.seq,
        session: history.session,
        streams: history.streams,
        events: nextEvents,
        queue: history.queue,
        dialogs: history.dialogs,
        projects: history.projects,
        sandboxRestartRequired: history.session.sandboxRestartRequired,
      });
    }
    if (!this.transport.send({ type: "session.history_ack", subId: frame.subId, index: frame.index })) {
      this.setSubscriptionError("connection_unavailable");
    }
  }

  private commitLoadedState(input: {
    readonly nodeId: string;
    readonly sessionId: string;
    readonly nodeEpoch: string;
    readonly seq: number;
    readonly session: Session;
    readonly streams: Stream[];
    readonly events: StreamEvent[];
    readonly queue: QueuedMessage[];
    readonly dialogs: Dialog[];
    readonly projects: ProjectRef[];
    readonly sandboxRestartRequired: boolean;
  }): void {
    const shouldBumpWorkspace = this.resyncing || this.session !== null;
    this.resetEventIndex(input.events, input.sessionId);
    const rootStreamId =
      input.streams.find((s) => s.role === "root")?.id ??
      input.streams[0]?.id ??
      "";
    const stopCheckEvents = rootStreamId
      ? this.eventIndex.getStreamRelevantEvents(rootStreamId, true)
      : this.eventIndex.getSessionEvents();
    const nextConfirmedStop = hasConfirmedStop(
      input.session,
      input.streams,
      stopCheckEvents,
      this.controlOps.getRestartState(input.nodeId, input.sessionId).phase === "requesting",
    );
    this.history = null;
    this.pendingResumeSnapshot = null;
    this.session = input.session;
    const loadedKey = sessionAddressKey(input.nodeId, input.sessionId);
    this.lastObservedTitles.set(loadedKey, input.session.title);
    this.streams = input.streams;
    this._events = input.events;
    this.queue = sortQueue(input.queue);
    this.dialogs = input.dialogs;
    this.projects = input.projects;
    this.sandboxRestartRequired = input.sandboxRestartRequired;
    this.controlOps.syncFromSession(
      input.nodeId,
      input.sessionId,
      input.session,
      true,
      nextConfirmedStop,
    );
    this.setCursor(input.nodeId, input.sessionId, {
      nodeEpoch: input.nodeEpoch,
      seq: input.seq,
    });
    this.loading = false;
    this.resyncing = false;
    this.subscriptionError = null;
    this.offlineSnapshot = null;
    this.snapshotAddressKey = sessionAddressKey(input.nodeId, input.sessionId);
    this.snapshotRevision += 1;
    this.saveActiveOfflineSnapshot(
      input.nodeId,
      input.sessionId,
      input.nodeEpoch,
      input.seq,
    );
    if (shouldBumpWorkspace) {
      this.clearToolDetailsCache();
      this.workspaceRevision += 1;
    }
  }

  private failHistory(subId: string): void {
    this.transport.send({ type: "unsubscribe.session", subId });
    this.setSubscriptionError("internal_error");
  }

  selectSubagent(streamId: string | null): void {
    this.selectedSubagentStreamId = streamId;
  }

  getStreamRelevantEvents(streamId: string): readonly StreamEvent[] {
    void this.indexResetVersion;
    void this.globalDeliveryVersion;
    void this.streamVersions.get(streamId);
    return this.eventIndex.getStreamRelevantEvents(streamId, false);
  }

  resolveChildSummary(stream: Stream, isStale: boolean): ChildRunSummary {
    const resetVer = this.indexResetVersion;
    const streamVer = this.streamVersions.get(stream.id) ?? 0;
    const deliveryVer = this.globalDeliveryVersion;
    const outcomes = this.childOutcomesMap;
    const ownerRecord = outcomes.get(stream.id) ?? null;
    const parentStream = stream.parentStreamId
      ? this.streams.find((s) => s.id === stream.parentStreamId)
      : undefined;
    const act = stream.activeActivity;
    const cacheKey = `${resetVer}:${streamVer}:${deliveryVer}:${isStale ? 1 : 0}:${
      ownerRecord ? ownerRecord.seq : -1
    }:${stream.status}:${stream.title ?? ""}:${stream.modelId ?? ""}:${
      stream.thinkingLevel ?? ""
    }:${stream.startedAt ?? ""}:${stream.finishedAt ?? ""}:${
      stream.hasPendingDialog ? 1 : 0
    }:${stream.targetNodeId ?? ""}:${stream.targetSessionId ?? ""}:${
      act ? `${act.kind}:${act.id}:${act.name ?? ""}:${act.category ?? ""}:${act.summary ?? ""}` : ""
    }:${parentStream?.id ?? ""}:${parentStream?.role ?? ""}:${parentStream?.title ?? ""}`;

    const cached = this.childSummaryCache[stream.id];
    if (cached && cached.key === cacheKey && cached.summary.stream === stream) {
      return cached.summary;
    }

    const relevant = this.eventIndex.getStreamRelevantEvents(stream.id, false);
    const skipSyntheticChildLaunches =
      !this.eventIndex.streamHasSyntheticChildLaunches(stream.id);
    const prepared: PreparedStreamHistory | undefined =
      !this.eventIndex.streamHasUserMessages(stream.id)
        ? {
            ...(this.activeSessionId ? { sessionId: this.activeSessionId } : {}),
            streamId: stream.id,
            scopedEvents: relevant,
            deliveries: EMPTY_STREAM_DELIVERY_INDEX,
          }
        : undefined;
    const nextTurnsState = projectStreamTurnsIncremental(
      this.childTurnsCache[stream.id] ?? null,
      relevant,
      stream.id,
      this.eventIndex.getResetEpoch(),
      {
        ...(this.activeSessionId ? { sessionId: this.activeSessionId } : {}),
        ...(prepared ? { prepared } : {}),
        skipSyntheticChildLaunches,
      },
    );
    this.childTurnsCache[stream.id] = nextTurnsState;
    const summary = resolveChildRunSummary(stream, relevant, this.streams, {
      ...(this.activeSessionId ? { sessionId: this.activeSessionId } : {}),
      isStale,
      childOutcomes: outcomes,
      projectedTurns: nextTurnsState.turns,
    });
    this.childSummaryCache[stream.id] = { key: cacheKey, summary };
    return summary;
  }

  private resetEventIndex(events: readonly StreamEvent[], sessionId?: string): void {
    this.eventIndex.reset(events, sessionId);
    this.streamVersions.clear();
    this.streamControlVersions.clear();
    this.streamPlanVersions.clear();
    this.childSummaryCache = Object.create(null);
    this.childTurnsCache = Object.create(null);
    this.rootTurnsCache = null;
    this.indexResetVersion += 1;
    this.globalDeliveryVersion = this.eventIndex.getGlobalDeliveryVersion();
    this.sessionEventsVersion = this.eventIndex.getSessionEventsVersion();
    this.usageVersion = this.eventIndex.getUsageVersion();
    this.handoffVersion = this.eventIndex.getHandoffVersion();
    this.childOutcomesVersion = this.eventIndex.getChildOutcomesVersion();
    this.dialogVersion = this.eventIndex.getDialogVersion();
    this.uncertainVersion = this.eventIndex.getUncertainVersion();
  }

  private appendEventToIndex(ev: StreamEvent): void {
    const delta = this.eventIndex.append([ev]);
    if (delta.appendedCount === 0) return;
    for (const streamId of delta.touchedStreamIds) {
      this.streamVersions.set(streamId, this.eventIndex.getStreamVersion(streamId));
    }
    for (const streamId of delta.controlTouchedStreamIds) {
      this.streamControlVersions.set(
        streamId,
        this.eventIndex.getStreamControlVersion(streamId),
      );
    }
    for (const streamId of delta.planTouchedStreamIds) {
      this.streamPlanVersions.set(
        streamId,
        this.eventIndex.getStreamPlanVersion(streamId),
      );
    }
    if (delta.globalDeliveryTouched) {
      this.globalDeliveryVersion = this.eventIndex.getGlobalDeliveryVersion();
    }
    if (delta.sessionEventsTouched) {
      this.sessionEventsVersion = this.eventIndex.getSessionEventsVersion();
    }
    if (delta.usageTouched) {
      this.usageVersion = this.eventIndex.getUsageVersion();
    }
    if (delta.handoffTouched) {
      this.handoffVersion = this.eventIndex.getHandoffVersion();
    }
    if (delta.childOutcomesTouched) {
      this.childOutcomesVersion = this.eventIndex.getChildOutcomesVersion();
    }
    if (delta.dialogTouched) {
      this.dialogVersion = this.eventIndex.getDialogVersion();
    }
    if (delta.uncertainTouched) {
      this.uncertainVersion = this.eventIndex.getUncertainVersion();
    }
  }

  getRestartEpoch(nodeId: string, sessionId: string): number {
    return this.controlOps.getRestartEpoch(nodeId, sessionId);
  }

  clearControlSessions(nodeId: string, removedIds: readonly string[]): void {
    this.controlOps.clearSessions(nodeId, removedIds);
    this.purgeOfflineSnapshots(nodeId, removedIds);
    for (const sessionId of removedIds) {
      const key = sessionAddressKey(nodeId, sessionId);
      this.manualRegeneratingTokens.delete(key);
      this.serverTitleGeneratingKeys.delete(key);
      this.lastObservedTitles.delete(key);
    }
  }

  isTitleGenerating(
    nodeId: string | null | undefined,
    sessionId: string | null | undefined,
  ): boolean {
    if (!nodeId || !sessionId) return false;
    const key = sessionAddressKey(nodeId, sessionId);
    return (
      this.manualRegeneratingTokens.has(key) ||
      this.serverTitleGeneratingKeys.has(key)
    );
  }

  isManualTitleRegenerating(
    nodeId: string | null | undefined,
    sessionId: string | null | undefined,
  ): boolean {
    if (!nodeId || !sessionId) return false;
    return this.manualRegeneratingTokens.has(sessionAddressKey(nodeId, sessionId));
  }

  /**
   * Immediately purges cached read-only offline snapshots for a node (all
   * sessions on that node when `sessionIds` is omitted, or specific sessions).
   */
  purgeOfflineSnapshots(
    nodeId: string,
    sessionIds?: readonly string[],
  ): void {
    if (sessionIds) {
      for (const sessionId of sessionIds) {
        this.offlineSnapshots.delete(sessionAddressKey(nodeId, sessionId));
        if (
          this.pendingResumeSnapshot &&
          this.pendingResumeSnapshot.nodeId === nodeId &&
          this.pendingResumeSnapshot.sessionId === sessionId
        ) {
          this.pendingResumeSnapshot = null;
        }
        if (
          this.isOfflineSnapshot &&
          this.activeNodeId === nodeId &&
          this.activeSessionId === sessionId
        ) {
          this.clearActiveOfflineView();
        }
      }
      return;
    }
    for (const [key, entry] of this.offlineSnapshots.entries()) {
      if (entry.nodeId === nodeId) {
        this.offlineSnapshots.delete(key);
      }
    }
    if (this.pendingResumeSnapshot && this.pendingResumeSnapshot.nodeId === nodeId) {
      this.pendingResumeSnapshot = null;
    }
    if (this.isOfflineSnapshot && this.activeNodeId === nodeId) {
      this.clearActiveOfflineView();
    }
  }

  hasOfflineSnapshot(nodeId: string, sessionId: string): boolean {
    return this.offlineSnapshots.has(sessionAddressKey(nodeId, sessionId));
  }

  getOfflineSnapshot(
    nodeId: string,
    sessionId: string,
  ): ReadOnlyOfflineSnapshot | null {
    return this.offlineSnapshots.get(sessionAddressKey(nodeId, sessionId)) ?? null;
  }

  dismissStopError(): void {
    if (!this.activeNodeId || !this.activeSessionId) return;
    this.controlOps.dismissStop(this.activeNodeId, this.activeSessionId);
  }

  reconcileStop(): void {
    if (!this.activeNodeId || !this.activeSessionId) return;
    this.resubscribe(true);
  }

  dismissRestartError(): void {
    if (!this.activeNodeId || !this.activeSessionId) return;
    this.controlOps.dismissRestart(this.activeNodeId, this.activeSessionId);
  }

  reconcileRestart(): void {
    if (!this.activeNodeId || !this.activeSessionId) return;
    this.resubscribe(true);
  }

  async stop(): Promise<void> {
    if (!this.activeNodeId || !this.activeSessionId) return;
    const nodeId = this.activeNodeId;
    const sessionId = this.activeSessionId;
    await this.controlOps.stop(nodeId, sessionId, () => {
      if (this.activeNodeId !== nodeId || this.activeSessionId !== sessionId) {
        return { status: null, confirmedStop: false };
      }
      return {
        status: this.session?.status ?? null,
        confirmedStop: this.confirmedStop,
      };
    });
  }

  async restart(): Promise<void> {
    if (!this.activeNodeId || !this.activeSessionId) return;
    await this.controlOps.restart(this.activeNodeId, this.activeSessionId);
  }

  patchSession(patch: Schemas["PatchSessionRequest"]): Promise<SessionMutationResult | null> {
    // Session metadata updates are committed and published in monotonic seq order
    // over the session subscription (with snapshot/history recovery on reconnect),
    // so the unordered HTTP response must not overwrite authoritative WS state.
    return this.runActiveRequest((api, nodeId, sessionId) =>
      api.patchSession(nodeId, sessionId, patch),
    );
  }

  async regenerateTitle(): Promise<Session | null> {
    // Authoritative session metadata updates arrive in monotonic seq order over
    // the session subscription, so the unordered HTTP response must not
    // overwrite WS state.
    const { api, activeNodeId: nodeId, activeSessionId: sessionId, generation } = this;
    if (!api || !nodeId || !sessionId) return null;
    if (!api.regenerateSessionTitle) {
      throw new Error("Перегенерация названия недоступна на этом сервере.");
    }
    const key = sessionAddressKey(nodeId, sessionId);
    if (this.manualRegeneratingTokens.has(key)) {
      return null;
    }
    const isCurrent = () =>
      generation === this.generation &&
      nodeId === this.activeNodeId &&
      sessionId === this.activeSessionId;

    const token = ++this.nextManualRegenToken;
    this.manualRegeneratingTokens.set(key, token);
    try {
      const updated = await api.regenerateSessionTitle(nodeId, sessionId);
      if (!isCurrent()) return null;
      return updated;
    } catch (error) {
      if (!isCurrent()) return null;
      throw error;
    } finally {
      if (this.manualRegeneratingTokens.get(key) === token) {
        this.manualRegeneratingTokens.delete(key);
      }
    }
  }

  /**
   * Sends a session PATCH addressed to an explicit (nodeId, sessionId) without
   * dropping the outcome when the active view changes. Authoritative session
   * state still comes exclusively from ordered WS frames.
   */
  patchSessionFor(
    nodeId: string,
    sessionId: string,
    patch: Schemas["PatchSessionRequest"],
  ): Promise<SessionMutationResult | null> {
    if (!this.api) return Promise.resolve(null);
    return this.api.patchSession(nodeId, sessionId, patch);
  }

  async deleteActiveSession(): Promise<boolean> {
    const { api, activeNodeId: nodeId, activeSessionId: sessionId, generation } = this;
    if (!api || !nodeId || !sessionId) return false;
    const isCurrent = () =>
      generation === this.generation &&
      nodeId === this.activeNodeId &&
      sessionId === this.activeSessionId;
    let deleted: Schemas["DeleteSessionResponse"];
    try {
      deleted = await api.deleteSession(nodeId, sessionId);
    } catch (error) {
      if (!isCurrent()) return false;
      throw error;
    }
    if (deleted.deleted) {
      this.clearCursor(nodeId, sessionId);
      this.purgeOfflineSnapshots(nodeId, [sessionId]);
      this.onSessionNotFound?.(nodeId, sessionId);
    }
    if (!isCurrent()) return false;
    this.close();
    return true;
  }

  inspectWorkspace(): Promise<WorkspaceView | null> {
    return this.runActiveRequest((api, nodeId, sessionId, signal) =>
      api.inspectWorkspaceWithSignal
        ? api.inspectWorkspaceWithSignal(nodeId, sessionId, signal)
        : api.inspectWorkspace(nodeId, sessionId),
    );
  }

  refreshChangeRequests(): Promise<Schemas["RefreshSessionChangeRequestsResponse"] | null> {
    return this.runActiveRequest((api, nodeId, sessionId) => {
      if (!api.refreshSessionChangeRequests) {
        return Promise.resolve({ changeRequests: [] });
      }
      return api.refreshSessionChangeRequests(nodeId, sessionId);
    });
  }

  getLocalDiff(opts?: {
    project?: string;
    cursor?: string;
    limit?: number;
    mode?: Schemas["DiffMode"];
    base?: string;
    commit?: string;
  }): Promise<WorkspaceDiff | null> {
    return this.runActiveRequest((api, nodeId, sessionId, signal) =>
      api.getLocalDiffWithSignal
        ? api.getLocalDiffWithSignal(nodeId, sessionId, opts, signal)
        : api.getLocalDiff(nodeId, sessionId, opts),
    );
  }

  private ensureActiveRequestSignal(): AbortSignal {
    if (!this.activeRequestAbort || this.activeRequestAbort.signal.aborted) {
      this.activeRequestAbort = new AbortController();
    }
    return this.activeRequestAbort.signal;
  }

  private abortActiveRequests(): void {
    if (this.activeRequestAbort) {
      this.activeRequestAbort.abort();
      this.activeRequestAbort = null;
    }
  }

  readSessionFile(path: string, ref?: string): Promise<Schemas["FileContent"] | null> {
    return this.runActiveRequest((api, nodeId, sessionId) =>
      ref
        ? api.readSessionFile(nodeId, sessionId, path, ref)
        : api.readSessionFile(nodeId, sessionId, path),
    );
  }

  private toolDetailsKey(req: ToolDetailsRequest): string {
    return `${req.streamId}\u0000${req.turnId}\u0000${req.toolCallId}`;
  }

  private clearToolDetailsCache(): void {
    this.toolDetailsEpoch += 1;
    this.toolDetailsCache.clear();
    this.toolDetailsInFlight.clear();
  }

  getCachedToolCallDetails(req: ToolDetailsRequest): ToolCallDetails | undefined {
    return this.toolDetailsCache.get(this.toolDetailsKey(req));
  }

  loadToolCallDetails(req: ToolDetailsRequest): Promise<ToolCallDetails | null> {
    const cached = this.getCachedToolCallDetails(req);
    if (cached !== undefined) {
      return Promise.resolve(cached);
    }
    if (!this.api?.getToolCallDetails) {
      return Promise.reject(new Error("Не удалось загрузить детали вызова."));
    }
    const key = this.toolDetailsKey(req);
    const existing = this.toolDetailsInFlight.get(key);
    if (existing) {
      return existing;
    }
    const startGen = this.generation;
    const startEpoch = this.toolDetailsEpoch;
    const promise = this.runActiveRequest((api, nodeId, sessionId, signal) =>
      api.getToolCallDetails!(
        nodeId,
        sessionId,
        {
          streamId: req.streamId,
          turnId: req.turnId,
          toolCallId: req.toolCallId,
        },
        signal,
      ),
    )
      .then((details) => {
        if (
          !details ||
          startGen !== this.generation ||
          startEpoch !== this.toolDetailsEpoch ||
          this.toolDetailsInFlight.get(key) !== promise
        ) {
          return null;
        }
        this.toolDetailsCache.delete(key);
        this.toolDetailsCache.set(key, details);
        while (this.toolDetailsCache.size > MAX_TOOL_DETAILS_CACHE) {
          const oldestKey = this.toolDetailsCache.keys().next().value;
          if (oldestKey === undefined) break;
          this.toolDetailsCache.delete(oldestKey);
        }
        return details;
      })
      .catch((err: unknown) => {
        if (
          startGen !== this.generation ||
          startEpoch !== this.toolDetailsEpoch ||
          this.toolDetailsInFlight.get(key) !== promise
        ) {
          return null;
        }
        throw err;
      })
      .finally(() => {
        if (this.toolDetailsInFlight.get(key) === promise) {
          this.toolDetailsInFlight.delete(key);
        }
      });
    this.toolDetailsInFlight.set(key, promise);
    return promise;
  }

  private async runActiveRequest<T>(
    request: (
      api: ZavodApi,
      nodeId: string,
      sessionId: string,
      signal: AbortSignal,
    ) => Promise<T>,
    apply?: (result: T) => void,
  ): Promise<T | null> {
    const { api, activeNodeId: nodeId, activeSessionId: sessionId, generation } = this;
    if (!api || !nodeId || !sessionId) return null;

    // Keep requests attached to the active view across subscription changes.
    // Leaving the view invalidates its requests even if the same address is reopened.
    const isCurrent = () =>
      generation === this.generation &&
      nodeId === this.activeNodeId &&
      sessionId === this.activeSessionId;
    const signal = this.ensureActiveRequestSignal();
    let result: T;
    try {
      result = await request(api, nodeId, sessionId, signal);
    } catch (error) {
      if (!isCurrent()) return null;
      throw error;
    }

    if (!isCurrent()) return null;
    apply?.(result);
    return result;
  }

  private sendSubscribe(
    subId: string,
    nodeId: string,
    sessionId: string,
    cursor?: NodeCursor,
  ): void {
    const sent = this.transport.send({
      type: "subscribe.session",
      subId,
      nodeId,
      sessionId,
      historyPages: true,
      deferToolBodies: true,
      ...(cursor ? { afterEpoch: cursor.nodeEpoch, afterSeq: cursor.seq } : {}),
    });
    if (!sent) {
      if (this.transport.status === "connecting") {
        // Initial WebSocket handshake is still in progress; onConnect will resubscribe.
        return;
      }
      this.setSubscriptionError("connection_unavailable");
    }
  }

  private setSubscriptionError(code: NonNullable<SessionStore["subscriptionError"]>): void {
    this.history = null;
    this.pendingResumeSnapshot = null;
    this.subscriptionError = code;
    this.loading = false;
    this.resyncing = false;
    if (
      (code === "node_offline" || code === "connection_unavailable") &&
      this.activeNodeId &&
      this.activeSessionId
    ) {
      this.hydrateReadOnlyOfflineSnapshot(
        this.activeNodeId,
        this.activeSessionId,
      );
    }
  }

  private recordServerTime(nodeId: string, serverTime?: string): void {
    const offset = computeServerClockOffsetMs(serverTime, this.now());
    if (offset !== null) {
      this.serverTimeOffsets = {
        ...this.serverTimeOffsets,
        [nodeId]: offset,
      };
    }
  }

  private saveActiveOfflineSnapshot(
    nodeId: string,
    sessionId: string,
    nodeEpoch: string,
    seq: number,
  ): void {
    if (!this.session || this.session.id !== sessionId) return;
    const key = sessionAddressKey(nodeId, sessionId);
    const { titleGenerating: _ephemeralTitleGenerating, ...persistedSession } =
      this.session;
    this.offlineSnapshots.delete(key);
    this.offlineSnapshots.set(key, {
      nodeId,
      sessionId,
      nodeEpoch,
      seq,
      savedAtMs: this.now(),
      session: persistedSession,
      streams: [...this.streams],
      events: this.events,
      queue: [...this.queue],
      dialogs: [...this.dialogs],
      projects: [...this.projects],
      sandboxRestartRequired: this.sandboxRestartRequired,
    });
    while (this.offlineSnapshots.size > MAX_OFFLINE_SNAPSHOTS) {
      const oldestKey = this.offlineSnapshots.keys().next().value;
      if (oldestKey === undefined) break;
      this.offlineSnapshots.delete(oldestKey);
    }
  }

  private hydrateReadOnlyOfflineSnapshot(
    nodeId: string,
    sessionId: string,
  ): void {
    const key = sessionAddressKey(nodeId, sessionId);
    const cached = this.offlineSnapshots.get(key);
    if (!cached) {
      this.offlineSnapshot = null;
      return;
    }

    // Refresh LRU order on read.
    this.offlineSnapshots.delete(key);
    this.offlineSnapshots.set(key, cached);

    // Expose cached history strictly through `offlineSnapshot` without
    // populating live `session` or restoring write/file/live permissions.
    this.offlineSnapshot = cached;
    if (this.session === null) {
      this.snapshotAddressKey = null;
    }
  }

  private purgeOfflineSnapshotsByEpoch(nodeId: string, nextEpoch: string): void {
    if (!nextEpoch) return;
    let activeInvalidated = false;
    for (const [key, entry] of this.offlineSnapshots.entries()) {
      if (entry.nodeId === nodeId && entry.nodeEpoch !== nextEpoch) {
        this.offlineSnapshots.delete(key);
        if (
          this.pendingResumeSnapshot &&
          this.pendingResumeSnapshot.nodeId === entry.nodeId &&
          this.pendingResumeSnapshot.sessionId === entry.sessionId
        ) {
          this.pendingResumeSnapshot = null;
        }
        if (
          this.offlineSnapshot &&
          this.offlineSnapshot.nodeId === entry.nodeId &&
          this.offlineSnapshot.sessionId === entry.sessionId
        ) {
          activeInvalidated = true;
        }
      }
    }
    if (activeInvalidated) {
      this.clearActiveOfflineView();
    }
    if (this.activeNodeId === nodeId && this.activeSessionId) {
      const activeCursor = this.getCursor(nodeId, this.activeSessionId);
      if (activeCursor && activeCursor.nodeEpoch !== nextEpoch) {
        this.clearToolDetailsCache();
      }
    }
  }

  private clearActiveOfflineView(): void {
    this.offlineSnapshot = null;
  }

  private setCursor(nodeId: string, sessionId: string, cursor: NodeCursor): void {
    const byNode = this.sessionCursor[nodeId] ?? {};
    this.sessionCursor[nodeId] = {
      ...byNode,
      [sessionId]: cursor,
    };
  }

  private clearStaleHistoryProjection(nodeId: string, sessionId: string): void {
    this.purgeOfflineSnapshots(nodeId, [sessionId]);
    this.clearToolDetailsCache();
    this.history = null;
    this.pendingResumeSnapshot = null;
    this.selectedSubagentStreamId = null;
    this.resetEventIndex([], sessionId);
    this._events = [];
    this.dialogs = [];
    this.streams = [];
    this.clearCursor(nodeId, sessionId);
  }

  private clearCursor(nodeId: string, sessionId: string): void {
    const byNode = this.sessionCursor[nodeId];
    if (!byNode || !(sessionId in byNode)) {
      return;
    }
    const next = { ...byNode };
    delete next[sessionId];
    this.sessionCursor[nodeId] = next;
  }

  private resetActiveView(): void {
    this.abortActiveRequests();
    this.clearToolDetailsCache();
    this.history = null;
    this.pendingResumeSnapshot = null;
    this.session = null;
    this.streams = [];
    this.resetEventIndex([]);
    this._events = [];
    this.queue = [];
    this.dialogs = [];
    this.projects = [];
    this.sandboxRestartRequired = false;
    this.loading = false;
    this.resyncing = false;
    this.lastResyncReason = null;
    this.subscriptionError = null;
    this.selectedSubagentStreamId = null;
    this.workspaceRevision = 0;
    this.snapshotAddressKey = null;
    this.offlineSnapshot = null;
  }

  private applyEventPayload(
    ev: StreamEvent,
    eventsWithCurrent: readonly StreamEvent[],
  ): void {
    const payload = ev.payload;
    switch (payload.kind) {
      case "stream": {
        const idx = this.streams.findIndex((s) => s.id === payload.stream.id);
        if (idx >= 0) {
          const next = [...this.streams];
          next[idx] = payload.stream;
          this.streams = next;
        } else {
          this.streams = [...this.streams, payload.stream];
        }
        return;
      }

      case "dialog": {
        if (payload.restoredFromArchive === true) {
          this.clearSessionArchivedAt();
        }
        const idx = this.dialogs.findIndex(
          (d) => d.requestId === payload.dialog.requestId,
        );
        if (idx >= 0) {
          const next = [...this.dialogs];
          next[idx] = payload.dialog;
          this.dialogs = next;
        } else {
          this.dialogs = [...this.dialogs, payload.dialog];
        }
        return;
      }

      case "queue": {
        if (this.session) {
          const nextSession: Session = {
            ...this.session,
            queuePaused: payload.queuePaused,
            hasUncertain:
              this.session.hasUncertain || payload.action === "uncertain",
          };
          if (payload.restoredFromArchive === true) {
            delete nextSession.archivedAt;
          }
          this.session = nextSession;
        }
        if (payload.action === "deleted" || payload.action === "dispatched") {
          const targetId = payload.messageId ?? payload.message?.id;
          if (targetId) {
            this.queue = this.queue.filter((m) => m.id !== targetId);
          }
        } else if (payload.action === "paused") {
          if (payload.message) {
            this.upsertQueueItem(payload.message);
          } else {
            this.queue = this.queue.map((message) =>
              message.state === "queued"
                ? { ...message, state: "paused", updatedAt: ev.createdAt }
                : message,
            );
          }
        } else if (payload.action === "resumed") {
          if (payload.message) {
            this.upsertQueueItem(payload.message);
          } else {
            this.queue = this.queue.map((message) =>
              message.state === "paused"
                ? { ...message, state: "queued", updatedAt: ev.createdAt }
                : message,
            );
          }
        } else if (payload.message) {
          this.upsertQueueItem(payload.message);
        }
        return;
      }

      case "session": {
        if (payload.session) {
          const prevTitle = this.session?.title;
          const rootId =
            this.streams.find((s) => s.role === "root")?.id ??
            this.streams[0]?.id ??
            "";
          const stopEvents = rootId
            ? this.eventIndex.getStreamRelevantEvents(rootId, true)
            : this.eventIndex.getSessionEvents();
          const nextConfirmedStop = hasConfirmedStop(
            payload.session,
            this.streams,
            stopEvents.length > 0 ? stopEvents : eventsWithCurrent,
            this.restarting,
          );
          this.session = payload.session;
          this.sandboxRestartRequired = payload.session.sandboxRestartRequired;
          if (this.activeNodeId && this.activeSessionId) {
            const key = sessionAddressKey(this.activeNodeId, this.activeSessionId);
            this.lastObservedTitles.set(key, payload.session.title);
            if (
              prevTitle !== undefined &&
              payload.session.title !== prevTitle &&
              payload.session.titleGenerating !== true
            ) {
              this.serverTitleGeneratingKeys.delete(key);
              this.manualRegeneratingTokens.delete(key);
            }
            this.controlOps.syncFromSession(
              this.activeNodeId,
              this.activeSessionId,
              payload.session,
              false,
              nextConfirmedStop,
            );
          }
        }
        if (payload.action === "project_attached" && payload.project) {
          this.upsertProject(payload.project);
          this.workspaceRevision += 1;
        }
        if (payload.action === "project_detached" && payload.projectName) {
          this.projects = this.projects.filter(
            (p) => p.name !== payload.projectName,
          );
          this.workspaceRevision += 1;
        }
        if (payload.sandboxRestartRequired !== undefined) {
          this.sandboxRestartRequired = payload.sandboxRestartRequired;
          if (this.session) {
            this.session = {
              ...this.session,
              sandboxRestartRequired: payload.sandboxRestartRequired,
            };
          }
        }
        return;
      }

      case "turn": {
        // Session updates carry the engine's status for the current root turn.
        // Turn events also include delivery receipts and child turns.
        if (
          this.session &&
          (payload.status === "uncertain" ||
            payload.deliveryState === "uncertain" ||
            payload.deliveryEvidence === "uncertain")
        ) {
          this.session = { ...this.session, hasUncertain: true };
        }
        if (
          payload.status === "completed" ||
          payload.status === "failed" ||
          payload.status === "interrupted"
        ) {
          this.workspaceRevision += 1;
        }
        return;
      }

      case "tool_call": {
        const key = this.toolDetailsKey({
          streamId: ev.streamId,
          turnId: ev.turnId ?? "",
          toolCallId: payload.toolCallId,
        });
        const removedCached = this.toolDetailsCache.delete(key);
        const removedInFlight = this.toolDetailsInFlight.delete(key);
        if (removedCached || removedInFlight) {
          this.toolDetailsEpoch += 1;
        }
        if (payload.status === "completed" || payload.status === "failed") {
          this.workspaceRevision += 1;
        }
        return;
      }

      case "message": {
        if (payload.restoredFromArchive === true) {
          this.clearSessionArchivedAt();
        }
        return;
      }

      case "thinking":
      case "plan":
        return;
    }
  }

  private clearSessionArchivedAt(): void {
    if (!this.session || this.session.archivedAt === undefined) {
      return;
    }
    const { archivedAt: _removed, ...rest } = this.session;
    this.session = rest;
  }

  private upsertQueueItem(msg: QueuedMessage): void {
    const idx = this.queue.findIndex((item) => item.id === msg.id);
    if (idx >= 0) {
      // Never roll back a newer queued message version on a late event or replay.
      if (msg.version < this.queue[idx].version) {
        return;
      }
      const next = [...this.queue];
      next[idx] = msg;
      this.queue = sortQueue(next);
    } else {
      this.queue = sortQueue([...this.queue, msg]);
    }
  }

  private upsertProject(project: ProjectRef): void {
    const idx = this.projects.findIndex((p) => p.name === project.name);
    if (idx >= 0) {
      const next = [...this.projects];
      next[idx] = project;
      this.projects = next;
    } else {
      this.projects = [...this.projects, project];
    }
  }
}
