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
  WorkspaceDiff,
  WorkspaceView,
  WSClientFrame,
  WSServerFrame,
} from "../gen/client.js";
import { ApiError, type ZavodApi } from "../lib/api.js";
import { sessionAddressKey } from "../lib/sessionList.js";
import { hasConfirmedStop, resolveActiveRootTurnId } from "../lib/steerTarget.js";
import { uuidv7 } from "../lib/uuidv7.js";

type SessionHistoryFrame = Schemas["SessionHistoryFrame"];

interface SessionHistoryAssembly {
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

export type StopPhase =
  | "idle"
  | "requesting"
  | "requested"
  | "completed"
  | "uncertain"
  | "failed";

export interface SessionTransport {
  send(frame: WSClientFrame): boolean;
  readonly status?: string;
}

function sortQueue(items: QueuedMessage[]): QueuedMessage[] {
  return [...items].sort((a, b) => a.position - b.position);
}

const STOP_UNCERTAIN_ERROR =
  "Связь оборвалась до подтверждения остановки процесса сессии. Команда могла остановить текущую или следующую работу, поставить очередь на паузу и отменить открытые запросы. Сверьте состояние сессии.";

function formatStopError(error: unknown): string {
  if (error instanceof ApiError) {
    if (error.isForbidden) {
      return "Не удалось остановить процесс сессии. Операция отклонена проверкой на машине.";
    }
    if (error.isNodeOffline) {
      return "Не удалось остановить процесс сессии. Машина не в сети.";
    }
    if (error.code === "unauthorized") {
      return "Не удалось остановить процесс сессии. Нужна авторизация.";
    }
    if (error.isNotFound) {
      return "Не удалось остановить процесс сессии. Сессия не найдена.";
    }
    if (
      error.isUncertain ||
      error.status === 0 ||
      error.status === 408 ||
      error.status >= 500 ||
      error.code === "internal_error"
    ) {
      return STOP_UNCERTAIN_ERROR;
    }
  }
  return "Не удалось остановить процесс сессии. Повторите попытку.";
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

  session = $state<Session | null>(null);
  streams = $state<Stream[]>([]);
  events = $state<StreamEvent[]>([]);
  queue = $state<QueuedMessage[]>([]);
  dialogs = $state<Dialog[]>([]);
  projects = $state<ProjectRef[]>([]);
  sandboxRestartRequired = $state(false);
  restarting = $state(false);
  restartError = $state<string | null>(null);
  stopping = $state(false);
  stopPhase = $state<StopPhase>("idle");
  stopError = $state<string | null>(null);

  loading = $state(false);
  resyncing = $state(false);
  lastResyncReason = $state<ResyncReason | null>(null);
  subscriptionError = $state<ErrorCode | "connection_unavailable" | null>(null);

  selectedSubagentStreamId = $state<string | null>(null);
  workspaceRevision = $state(0);
  snapshotRevision = $state(0);
  snapshotAddressKey = $state<string | null>(null);

  private readonly transport: SessionTransport;
  private readonly api?: ZavodApi;
  private readonly generateSubId: () => string;
  private readonly onSessionNotFound?: (nodeId: string, sessionId: string) => void;
  private readonly onSessionRestarted?: (nodeId: string, sessionId: string) => void;
  private history: SessionHistoryAssembly | null = null;

  constructor(
    transport: SessionTransport,
    api?: ZavodApi,
    generateSubId: () => string = uuidv7,
    onSessionNotFound?: (nodeId: string, sessionId: string) => void,
    onSessionRestarted?: (nodeId: string, sessionId: string) => void,
  ) {
    this.transport = transport;
    this.api = api;
    this.generateSubId = generateSubId;
    this.onSessionNotFound = onSessionNotFound;
    this.onSessionRestarted = onSessionRestarted;
  }

  rootStream = $derived.by<Stream | null>(() => {
    return this.streams.find((s) => s.role === "root") ?? this.streams[0] ?? null;
  });

  subagentStreams = $derived.by<Stream[]>(() => {
    return this.streams.filter((s) => s.role === "subagent");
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

  hasUncertain = $derived.by<boolean>(() => {
    if (this.session?.hasUncertain) return true;
    if (this.queue.some((q) => q.state === "uncertain")) return true;
    if (this.dialogs.some((d) => d.state === "uncertain")) return true;
    return this.events.some(
      (e) =>
        e.payload.kind === "turn" &&
        (e.payload.status === "uncertain" ||
          e.payload.deliveryState === "uncertain" ||
          e.payload.deliveryEvidence === "uncertain"),
    );
  });

  activeRootTurnId = $derived.by<string | null>(() => {
    return resolveActiveRootTurnId(
      this.session,
      this.streams,
      this.events,
      this.restarting,
    );
  });

  confirmedStop = $derived.by<boolean>(() => {
    return hasConfirmedStop(
      this.session,
      this.streams,
      this.events,
      this.restarting,
    );
  });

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

    const existingCursor =
      isSameSession && this.session?.id === sessionId
        ? this.getCursor(nodeId, sessionId)
        : undefined;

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
      this.sendSubscribe(nextSubId, nodeId, sessionId, undefined);
    } else {
      const cursor =
        this.session?.id === sessionId ? this.getCursor(nodeId, sessionId) : undefined;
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

  handleFrame(frame: WSServerFrame): void {
    if (frame.type === "node.status") {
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
        const shouldBumpWorkspace = this.resyncing || this.session !== null;
        const prevStatus = this.session?.status ?? null;
        const nextStreams = [...frame.state.streams];
        const sortedEvents = [...frame.state.events].sort((a, b) => a.seq - b.seq);
        const nextConfirmedStop = hasConfirmedStop(
          frame.state.session,
          nextStreams,
          sortedEvents,
          this.restarting,
        );
        this.history = null;
        this.session = frame.state.session;
        this.streams = nextStreams;
        this.events = sortedEvents;
        this.queue = sortQueue(frame.state.queue);
        this.dialogs = [...frame.state.dialogs];
        this.projects = [...frame.state.projects];
        this.sandboxRestartRequired =
          frame.state.sandboxRestartRequired ||
          frame.state.session.sandboxRestartRequired;
        this.syncStopStateFromSession(
          prevStatus,
          frame.state.session,
          true,
          nextConfirmedStop,
        );
        this.setCursor(frame.nodeId, frame.sessionId, {
          nodeEpoch: frame.nodeEpoch,
          seq: frame.seq,
        });
        this.loading = false;
        this.resyncing = false;
        this.subscriptionError = null;
        this.snapshotAddressKey = sessionAddressKey(frame.nodeId, frame.sessionId);
        this.snapshotRevision += 1;
        if (shouldBumpWorkspace) {
          this.workspaceRevision += 1;
        }
        return;
      }

      case "session.events": {
        if (this.history) return;
        const cursor = this.getCursor(frame.nodeId, frame.sessionId);
        if (cursor && cursor.nodeEpoch !== frame.nodeEpoch) {
          this.lastResyncReason = "epoch_changed";
          this.resyncing = true;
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
        if (incoming.length === 0) return;

        const nextEvents = [...this.events];
        let highestSeq = minSeq;
        for (const ev of incoming) {
          nextEvents.push(ev);
          this.applyEventPayload(ev, nextEvents);
          if (ev.seq > highestSeq) {
            highestSeq = ev.seq;
          }
        }
        this.events = nextEvents;
        this.setCursor(frame.nodeId, frame.sessionId, {
          nodeEpoch: frame.nodeEpoch,
          seq: highestSeq,
        });
        return;
      }

      case "session.subscription_error": {
        if (frame.code === "not_found") {
          this.transport.send({ type: "unsubscribe.session", subId: frame.subId });
          this.activeSubId = null;
          this.generation += 1;
          this.resetActiveView();
          this.clearCursor(frame.nodeId, frame.sessionId);
          this.onSessionNotFound?.(frame.nodeId, frame.sessionId);
        }
        this.setSubscriptionError(frame.code);
        return;
      }

      case "session.resync_required": {
        this.lastResyncReason = frame.reason;
        this.resubscribe(frame.reason === "epoch_changed" || frame.reason === "seq_gap");
        return;
      }
    }
  }

  private acceptHistoryPage(frame: SessionHistoryFrame): void {
    if (frame.index === 0 && !this.history && frame.session?.id === frame.sessionId &&
        !frame.done && frame.nodeEpoch && frame.seq >= frame.baseSeq && frame.baseSeq >= 0) {
      const cursor = this.getCursor(frame.nodeId, frame.sessionId);
      if (frame.baseSeq > 0 &&
          (this.session?.id !== frame.sessionId || cursor?.nodeEpoch !== frame.nodeEpoch ||
           cursor.seq !== frame.baseSeq)) {
        this.resubscribe(true);
        return;
      }
      this.history = {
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
      const shouldBumpWorkspace = this.resyncing || this.session !== null;
      const prevStatus = this.session?.status ?? null;
      const nextEvents =
        history.baseSeq > 0 ? this.events.concat(history.events) : history.events;
      const nextConfirmedStop = hasConfirmedStop(
        history.session,
        history.streams,
        nextEvents,
        this.restarting,
      );
      this.session = history.session;
      this.streams = history.streams;
      this.events = nextEvents;
      this.queue = sortQueue(history.queue);
      this.dialogs = history.dialogs;
      this.projects = history.projects;
      this.sandboxRestartRequired = history.session.sandboxRestartRequired;
      this.syncStopStateFromSession(
        prevStatus,
        history.session,
        true,
        nextConfirmedStop,
      );
      this.setCursor(frame.nodeId, frame.sessionId, { nodeEpoch: history.nodeEpoch, seq: history.seq });
      this.history = null;
      this.loading = false;
      this.resyncing = false;
      this.subscriptionError = null;
      this.snapshotAddressKey = sessionAddressKey(frame.nodeId, frame.sessionId);
      this.snapshotRevision += 1;
      if (shouldBumpWorkspace) {
        this.workspaceRevision += 1;
      }
    }
    if (!this.transport.send({ type: "session.history_ack", subId: frame.subId, index: frame.index })) {
      this.setSubscriptionError("connection_unavailable");
    }
  }

  private failHistory(subId: string): void {
    this.transport.send({ type: "unsubscribe.session", subId });
    this.setSubscriptionError("internal_error");
  }

  selectSubagent(streamId: string | null): void {
    this.selectedSubagentStreamId = streamId;
  }

  dismissStopError(): void {
    this.stopError = null;
    if (
      this.stopPhase === "failed" ||
      this.stopPhase === "completed" ||
      this.stopPhase === "uncertain"
    ) {
      this.stopPhase = "idle";
    }
  }

  reconcileStop(): void {
    if (!this.activeNodeId || !this.activeSessionId) return;
    this.resubscribe(true);
  }

  async stop(): Promise<void> {
    if (
      this.stopPending ||
      this.stopPhase === "uncertain" ||
      !this.activeNodeId ||
      !this.activeSessionId
    ) {
      return;
    }
    const generation = this.generation;
    const nodeId = this.activeNodeId;
    const sessionId = this.activeSessionId;
    const isSameView = () =>
      this.generation === generation &&
      this.activeNodeId === nodeId &&
      this.activeSessionId === sessionId;
    this.stopping = true;
    this.stopPhase = "requesting";
    this.stopError = null;
    try {
      await this.runActiveRequest((api, nId, sId) => api.stopSession(nId, sId));
      if (!isSameView() || this.stopPhase !== "requesting") return;
      if (this.session?.status === "interrupted" && this.confirmedStop) {
        this.stopPhase = "completed";
      } else if (
        this.session?.status === "idle" ||
        this.session?.status === "error"
      ) {
        this.stopPhase = "idle";
      } else {
        this.stopPhase = "requested";
      }
    } catch (error) {
      if (!isSameView() || this.stopPhase !== "requesting") return;
      const isUncertain =
        (error instanceof ApiError && error.isUncertain) ||
        !(error instanceof ApiError);
      this.stopPhase = isUncertain ? "uncertain" : "failed";
      this.stopError = isUncertain
        ? STOP_UNCERTAIN_ERROR
        : formatStopError(error);
    } finally {
      if (isSameView()) {
        this.stopping = false;
      }
    }
  }

  async restart(): Promise<void> {
    if (this.restarting || !this.api || !this.activeNodeId || !this.activeSessionId) {
      return;
    }
    const generation = this.generation;
    const nodeId = this.activeNodeId;
    const sessionId = this.activeSessionId;
    const isCurrent = () =>
      generation === this.generation &&
      nodeId === this.activeNodeId &&
      sessionId === this.activeSessionId;
    this.restarting = true;
    this.restartError = null;
    try {
      await this.api.restartSession(nodeId, sessionId);
      this.onSessionRestarted?.(nodeId, sessionId);
    } catch (error) {
      if (isCurrent()) {
        this.restartError = error instanceof Error ? error.message : "Request failed";
      }
    } finally {
      if (isCurrent()) this.restarting = false;
    }
  }

  async resumeQueue(): Promise<void> {
    await this.runActiveRequest((api, nodeId, sessionId) => api.resumeQueue(nodeId, sessionId));
  }

  patchSession(patch: Schemas["PatchSessionRequest"]): Promise<Session | null> {
    // Session metadata updates are committed and published in monotonic seq order
    // over the session subscription (with snapshot/history recovery on reconnect),
    // so the unordered HTTP response must not overwrite authoritative WS state.
    return this.runActiveRequest((api, nodeId, sessionId) =>
      api.patchSession(nodeId, sessionId, patch),
    );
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
  ): Promise<Session | null> {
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
      this.onSessionNotFound?.(nodeId, sessionId);
    }
    if (!isCurrent()) return false;
    this.close();
    return true;
  }

  inspectWorkspace(): Promise<WorkspaceView | null> {
    return this.runActiveRequest((api, nodeId, sessionId) => api.inspectWorkspace(nodeId, sessionId));
  }

  getLocalDiff(opts?: {
    project?: string;
    cursor?: string;
    limit?: number;
  }): Promise<WorkspaceDiff | null> {
    return this.runActiveRequest((api, nodeId, sessionId) => api.getLocalDiff(nodeId, sessionId, opts));
  }

  private async runActiveRequest<T>(
    request: (api: ZavodApi, nodeId: string, sessionId: string) => Promise<T>,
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
    let result: T;
    try {
      result = await request(api, nodeId, sessionId);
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
    this.subscriptionError = code;
    this.loading = false;
    this.resyncing = false;
  }

  private setCursor(nodeId: string, sessionId: string, cursor: NodeCursor): void {
    const byNode = this.sessionCursor[nodeId] ?? {};
    this.sessionCursor[nodeId] = {
      ...byNode,
      [sessionId]: cursor,
    };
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
    this.history = null;
    this.session = null;
    this.streams = [];
    this.events = [];
    this.queue = [];
    this.dialogs = [];
    this.projects = [];
    this.sandboxRestartRequired = false;
    this.restarting = false;
    this.restartError = null;
    this.stopping = false;
    this.stopPhase = "idle";
    this.stopError = null;
    this.loading = false;
    this.resyncing = false;
    this.lastResyncReason = null;
    this.subscriptionError = null;
    this.selectedSubagentStreamId = null;
    this.workspaceRevision = 0;
    this.snapshotAddressKey = null;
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
          const prevStatus = this.session?.status ?? null;
          const nextConfirmedStop = hasConfirmedStop(
            payload.session,
            this.streams,
            eventsWithCurrent,
            this.restarting,
          );
          this.session = payload.session;
          this.sandboxRestartRequired = payload.session.sandboxRestartRequired;
          this.syncStopStateFromSession(
            prevStatus,
            payload.session,
            false,
            nextConfirmedStop,
          );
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
        return;
    }
  }

  private syncStopStateFromSession(
    prevStatus: Session["status"] | null,
    nextSession: Session,
    fromSnapshot: boolean,
    isConfirmedStop: boolean,
  ): void {
    const awaitingStop =
      this.stopPhase === "requesting" ||
      this.stopPhase === "requested" ||
      this.stopPhase === "uncertain" ||
      prevStatus === "stopping";

    if (nextSession.status === "stopping") {
      if (
        this.stopPhase === "requesting" ||
        this.stopPhase === "uncertain" ||
        this.stopPhase === "failed"
      ) {
        this.stopPhase = "requested";
        this.stopError = null;
      }
      return;
    }

    if (nextSession.status === "interrupted") {
      if (isConfirmedStop && awaitingStop) {
        this.stopPhase = "completed";
        this.stopError = null;
      } else if (
        fromSnapshot &&
        (this.stopPhase === "requested" || this.stopPhase === "uncertain")
      ) {
        this.stopPhase = "idle";
        this.stopError = null;
      }
      return;
    }

    if (nextSession.status === "idle" || nextSession.status === "error") {
      if (
        fromSnapshot &&
        (this.stopPhase === "requested" || this.stopPhase === "uncertain")
      ) {
        this.stopPhase = "idle";
        this.stopError = null;
      }
      return;
    }

    if (
      nextSession.status === "running" ||
      nextSession.status === "waiting_input"
    ) {
      if (
        this.stopPhase === "completed" ||
        this.stopPhase === "failed" ||
        (fromSnapshot &&
          (this.stopPhase === "requested" || this.stopPhase === "uncertain"))
      ) {
        this.stopPhase = "idle";
        this.stopError = null;
      }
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
