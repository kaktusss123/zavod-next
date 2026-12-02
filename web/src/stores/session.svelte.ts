import type {
  Dialog,
  FileContent,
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
import type { ZavodApi } from "../lib/api.js";
import { uuidv7 } from "../lib/uuidv7.js";

export interface SessionTransport {
  send(frame: WSClientFrame): boolean;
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

  sessionCursor = $state<Record<string, Record<string, NodeCursor>>>({});

  session = $state<Session | null>(null);
  streams = $state<Stream[]>([]);
  events = $state<StreamEvent[]>([]);
  queue = $state<QueuedMessage[]>([]);
  dialogs = $state<Dialog[]>([]);
  projects = $state<ProjectRef[]>([]);
  sandboxRestartRequired = $state(false);

  loading = $state(false);
  resyncing = $state(false);
  lastResyncReason = $state<ResyncReason | null>(null);
  error = $state<string | null>(null);

  selectedSubagentStreamId = $state<string | null>(null);

  private readonly transport: SessionTransport;
  private readonly api?: ZavodApi;
  private readonly generateSubId: () => string;

  constructor(
    transport: SessionTransport,
    api?: ZavodApi,
    generateSubId: () => string = uuidv7,
  ) {
    this.transport = transport;
    this.api = api;
    this.generateSubId = generateSubId;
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
      (e) => e.payload.kind === "turn" && e.payload.status === "uncertain",
    );
  });

  getCursor(nodeId: string, sessionId: string): NodeCursor | undefined {
    return this.sessionCursor[nodeId]?.[sessionId];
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
      this.resetActiveView();
    }

    this.activeNodeId = nodeId;
    this.activeSessionId = sessionId;
    this.activeSubId = nextSubId;
    this.loading = !isSameSession || this.session === null;
    this.resyncing = false;
    this.error = null;

    const existingCursor =
      isSameSession && this.session?.id === sessionId
        ? this.getCursor(nodeId, sessionId)
        : undefined;

    this.sendSubscribe(nextSubId, nodeId, sessionId, existingCursor);
    return nextSubId;
  }

  close(): void {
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
    if (!this.activeNodeId || !this.activeSessionId) {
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

    if (forceFullSnapshot) {
      this.clearCursor(nodeId, sessionId);
      this.sendSubscribe(nextSubId, nodeId, sessionId, undefined);
    } else {
      const cursor =
        this.session?.id === sessionId ? this.getCursor(nodeId, sessionId) : undefined;
      this.sendSubscribe(nextSubId, nodeId, sessionId, cursor);
    }

    return nextSubId;
  }

  handleFrame(frame: WSServerFrame): void {
    if (
      frame.type !== "session.snapshot" &&
      frame.type !== "session.events" &&
      frame.type !== "session.resync_required"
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
      case "session.snapshot": {
        this.session = frame.state.session;
        this.streams = [...frame.state.streams];
        this.events = [...frame.state.events].sort((a, b) => a.seq - b.seq);
        this.queue = sortQueue(frame.state.queue);
        this.dialogs = [...frame.state.dialogs];
        this.projects = [...frame.state.projects];
        this.sandboxRestartRequired =
          frame.state.sandboxRestartRequired ||
          frame.state.session.sandboxRestartRequired;
        this.setCursor(frame.nodeId, frame.sessionId, {
          nodeEpoch: frame.nodeEpoch,
          seq: frame.seq,
        });
        this.loading = false;
        this.resyncing = false;
        this.error = null;
        return;
      }

      case "session.events": {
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

        if (incoming.length === 0) {
          return;
        }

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
        this.loading = false;
        this.resyncing = false;
        return;
      }

      case "session.resync_required": {
        this.lastResyncReason = frame.reason;
        this.resyncing = true;
        this.resubscribe(true);
        return;
      }
    }
  }

  selectSubagent(streamId: string | null): void {
    this.selectedSubagentStreamId = streamId;
  }

  async stop(): Promise<void> {
    if (!this.api || !this.activeNodeId || !this.activeSessionId) return;
    await this.api.stopSession(this.activeNodeId, this.activeSessionId);
  }

  async resumeQueue(): Promise<void> {
    if (!this.api || !this.activeNodeId || !this.activeSessionId) return;
    await this.api.resumeQueue(this.activeNodeId, this.activeSessionId);
  }

  async updateQueuedMessage(msgId: string, text: string): Promise<QueuedMessage | null> {
    if (!this.api || !this.activeNodeId || !this.activeSessionId) return null;
    const updated = await this.api.updateQueuedMessage(
      this.activeNodeId,
      this.activeSessionId,
      msgId,
      text,
    );
    this.upsertQueueItem(updated);
    return updated;
  }

  async deleteQueuedMessage(msgId: string): Promise<void> {
    if (!this.api || !this.activeNodeId || !this.activeSessionId) return;
    await this.api.deleteQueuedMessage(
      this.activeNodeId,
      this.activeSessionId,
      msgId,
    );
    this.queue = this.queue.filter((m) => m.id !== msgId);
  }

  async patchSession(patch: Schemas["PatchSessionRequest"]): Promise<Session | null> {
    if (!this.api || !this.activeNodeId || !this.activeSessionId) return null;
    const updated = await this.api.patchSession(
      this.activeNodeId,
      this.activeSessionId,
      patch,
    );
    this.session = updated;
    this.sandboxRestartRequired = updated.sandboxRestartRequired;
    return updated;
  }

  async deleteActiveSession(): Promise<boolean> {
    if (!this.api || !this.activeNodeId || !this.activeSessionId) return false;
    await this.api.deleteSession(this.activeNodeId, this.activeSessionId);
    this.close();
    return true;
  }

  async attachProject(path: string): Promise<Schemas["ProjectMutationResponse"] | null> {
    if (!this.api || !this.activeNodeId || !this.activeSessionId) return null;
    const res = await this.api.attachProject(
      this.activeNodeId,
      this.activeSessionId,
      path,
    );
    this.upsertProject(res.project);
    this.sandboxRestartRequired = res.sandboxRestartRequired;
    return res;
  }

  async detachProject(name: string): Promise<Schemas["DetachProjectResponse"] | null> {
    if (!this.api || !this.activeNodeId || !this.activeSessionId) return null;
    const res = await this.api.detachProject(
      this.activeNodeId,
      this.activeSessionId,
      name,
    );
    this.projects = this.projects.filter((p) => p.name !== res.projectName);
    this.sandboxRestartRequired = res.sandboxRestartRequired;
    return res;
  }

  async inspectWorkspace(): Promise<WorkspaceView | null> {
    if (!this.api || !this.activeNodeId || !this.activeSessionId) return null;
    const view = await this.api.inspectWorkspace(
      this.activeNodeId,
      this.activeSessionId,
    );
    this.sandboxRestartRequired = view.sandboxRestartRequired;
    return view;
  }

  async getLocalDiff(opts?: {
    project?: string;
    cursor?: string;
    limit?: number;
  }): Promise<WorkspaceDiff | null> {
    if (!this.api || !this.activeNodeId || !this.activeSessionId) return null;
    return this.api.getLocalDiff(this.activeNodeId, this.activeSessionId, opts);
  }

  async readFile(path: string): Promise<FileContent | null> {
    if (!this.api || !this.activeNodeId || !this.activeSessionId) return null;
    return this.api.readSessionFile(this.activeNodeId, this.activeSessionId, path);
  }

  private sendSubscribe(
    subId: string,
    nodeId: string,
    sessionId: string,
    cursor?: NodeCursor,
  ): void {
    this.transport.send({
      type: "subscribe.session",
      subId,
      nodeId,
      sessionId,
      ...(cursor ? { afterEpoch: cursor.nodeEpoch, afterSeq: cursor.seq } : {}),
    });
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
    this.session = null;
    this.streams = [];
    this.events = [];
    this.queue = [];
    this.dialogs = [];
    this.projects = [];
    this.sandboxRestartRequired = false;
    this.loading = false;
    this.resyncing = false;
    this.lastResyncReason = null;
    this.error = null;
    this.selectedSubagentStreamId = null;
  }

  private applyEventPayload(ev: StreamEvent, events: readonly StreamEvent[]): void {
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
          this.session = {
            ...this.session,
            queuePaused: payload.queuePaused,
            hasUncertain:
              this.session.hasUncertain || payload.action === "uncertain",
          };
        }
        if (payload.action === "deleted" || payload.action === "dispatched") {
          const targetId = payload.messageId ?? payload.message?.id;
          if (targetId) {
            this.queue = this.queue.filter((m) => m.id !== targetId);
          }
        } else if (payload.message) {
          this.upsertQueueItem(payload.message);
        }
        return;
      }

      case "session": {
        if (payload.session) {
          this.session = payload.session;
          this.sandboxRestartRequired = payload.session.sandboxRestartRequired;
        }
        if (payload.action === "project_attached" && payload.project) {
          this.upsertProject(payload.project);
        }
        if (payload.action === "project_detached" && payload.projectName) {
          this.projects = this.projects.filter(
            (p) => p.name !== payload.projectName,
          );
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
        if (!this.session) return;
        const firstAttempt = payload.deliveryAttemptId && ev.turnId
          ? events.find((event) =>
              event.turnId === ev.turnId &&
              event.payload.kind === "message" &&
              event.payload.role === "user" &&
              event.payload.deliveryAttemptId,
            )?.payload
          : undefined;
        const isSteerDelivery = firstAttempt?.kind === "message" &&
          firstAttempt.deliveryAttemptId !== payload.deliveryAttemptId;
        const nextStatus =
          isSteerDelivery
            ? this.session.status
            : payload.status === "started"
            ? "running"
            : payload.status === "completed"
              ? "idle"
              : payload.status === "interrupted"
                ? "interrupted"
                : payload.status === "failed"
                  ? "error"
                  : this.session.status;
        this.session = {
          ...this.session,
          status: nextStatus,
          hasUncertain:
            this.session.hasUncertain || payload.status === "uncertain",
        };
        return;
      }

      case "message":
      case "thinking":
      case "tool_call":
        return;
    }
  }

  private upsertQueueItem(msg: QueuedMessage): void {
    const idx = this.queue.findIndex((item) => item.id === msg.id);
    if (idx >= 0) {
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
