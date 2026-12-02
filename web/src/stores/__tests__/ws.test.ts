import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Session, ShellDeltaFrame, ShellSnapshotFrame, StreamEvent, WSServerFrame } from "../../gen/client.js";
import { projectStreamTurns } from "../../lib/xray.js";
import { createAppStores } from "../app.svelte.js";
import { WSStore } from "../ws.svelte.js";

class FakeWebSocket {
  static instances: FakeWebSocket[] = [];
  readyState = 0; // CONNECTING
  sent: string[] = [];
  closed = false;
  onopen: ((ev: Event) => void) | null = null;
  onmessage: ((ev: MessageEvent) => void) | null = null;
  onerror: ((ev: Event) => void) | null = null;
  onclose: ((ev: CloseEvent) => void) | null = null;

  readonly url: string;

  constructor(url: string) {
    this.url = url;
    FakeWebSocket.instances.push(this);
  }

  send(data: string): void {
    this.sent.push(data);
  }

  close(): void {
    this.closed = true;
    this.readyState = 3; // CLOSED
  }

  emitOpen(): void {
    this.readyState = 1; // OPEN
    this.onopen?.(new Event("open"));
  }

  emitMessage(frame: WSServerFrame): void {
    this.onmessage?.(new MessageEvent("message", { data: JSON.stringify(frame) }));
  }

  emitClose(): void {
    this.readyState = 3;
    this.onclose?.(new CloseEvent("close"));
  }
}

describe("WSStore reconnect & stale socket isolation", () => {
  beforeEach(() => {
    FakeWebSocket.instances = [];
    vi.useFakeTimers();
  });

  afterEach(() => {
    vi.useRealTimers();
  });

  it("ignores ghost callbacks from stale sockets after reconnect", () => {
    const frames: WSServerFrame[] = [];
    let connectCount = 0;

    const ws = new WSStore({
      url: "ws://localhost/api/ws",
      WebSocketImpl: FakeWebSocket as unknown as typeof WebSocket,
      baseDelayMs: 200,
      maxDelayMs: 1000,
      jitterRatio: 0,
    });

    ws.onFrame((f) => frames.push(f));
    ws.onConnect(() => {
      connectCount += 1;
    });

    ws.connect();
    expect(FakeWebSocket.instances).toHaveLength(1);
    const sock1 = FakeWebSocket.instances[0];
    const savedOnMessage1 = sock1.onmessage;
    const savedOnClose1 = sock1.onclose;

    sock1.emitOpen();
    expect(ws.status).toBe("connected");
    expect(connectCount).toBe(1);

    // Drop connection -> schedules reconnect after 200ms
    sock1.emitClose();
    expect(ws.status).toBe("reconnecting");

    sock1.emitMessage({ type: "node.status", nodeId: "ghost-node", state: "offline" });
    savedOnClose1?.(new CloseEvent("close"));
    expect(frames).toHaveLength(0);
    expect(ws.reconnectAttempt).toBe(1);

    vi.advanceTimersByTime(200);
    expect(FakeWebSocket.instances).toHaveLength(2);
    const sock2 = FakeWebSocket.instances[1];
    sock2.emitOpen();
    expect(ws.status).toBe("connected");
    expect(connectCount).toBe(2);

    // Simulate a ghost callback still firing from sock1 even after sock2 is active!
    savedOnMessage1?.(
      new MessageEvent("message", {
        data: JSON.stringify({
          type: "node.status",
          nodeId: "ghost-node",
          state: "offline",
        }),
      }),
    );
    savedOnClose1?.(new CloseEvent("close"));

    // Ghost frame MUST be ignored and active connection MUST stay connected
    expect(frames).toHaveLength(0);
    expect(ws.status).toBe("connected");

    // Live frame on sock2 IS delivered
    sock2.emitMessage({
      type: "node.status",
      nodeId: "live-node",
      state: "online",
    });
    expect(frames).toHaveLength(1);
    expect(frames[0].type).toBe("node.status");

    ws.disconnect();
    expect(ws.status).toBe("disconnected");
  });

  it("ends partial history only for an accepted removal of the active session", () => {
    const app = createAppStores({
      wsOptions: { WebSocketImpl: FakeWebSocket as unknown as typeof WebSocket },
    });
    app.ws.connect();
    const socket = FakeWebSocket.instances[0];
    socket.emitOpen();

    const nodeId = "office";
    const sessionId = "shared-id";
    const nodeEpoch = "current";
    const seq = 10;
    const subId = app.session.open(nodeId, sessionId);
    const address = { nodeId, sessionId, subId };
    const session: Session = {
      id: sessionId, title: "Test", harness: "pi", workspaceDir: "/tmp/test",
      status: "idle", queuePaused: false, hasUncertain: false,
      sandboxRestartRequired: false, createdAt: "2026-01-01T00:00:00Z",
      updatedAt: "2026-01-01T00:00:00Z",
    };
    const snapshot: ShellSnapshotFrame = { type: "shell.snapshot", nodeId, nodeEpoch, seq, items: [] };
    const summary = { ...session, nodeId, queuedCount: 0, pendingDialogsCount: 0 };
    const removal: ShellDeltaFrame = {
      type: "shell.delta", nodeId, nodeEpoch, seq: seq + 1,
      upserts: [], removedIds: [sessionId],
    };
    const page = {
      type: "session.history", ...address, nodeEpoch, seq, baseSeq: 0,
    } as const;
    socket.emitMessage({ ...page, index: 0, done: false, session });

    app.composer.setDraftText("home", sessionId, "Keep this draft");
    const generation = app.session.openGeneration;
    // A delta needs a baseline for its own node and epoch.
    socket.emitMessage(removal);
    socket.emitMessage({ ...snapshot, nodeId: "home", items: [{ ...summary, nodeId: "home" }] });
    socket.emitMessage({ ...removal, nodeId: "home" });
    expect(app.shell.sessionsByNode.home).toEqual([]);
    socket.emitMessage(snapshot);
    socket.emitMessage({ ...removal, seq });
    socket.emitMessage({ ...removal, nodeEpoch: "old" });
    socket.emitMessage({ ...removal, upserts: [summary] });
    expect(app.shell.sessionsByNode.office).toEqual([summary]);
    socket.emitMessage({ type: "node.status", nodeId, state: "online", nodeEpoch: "next" });
    socket.emitMessage({ ...removal, seq: seq + 2 });
    expect(app.session.activeSubId).toBe(subId);
    expect(app.session.subscriptionError).toBeNull();
    expect(app.session.loading).toBe(true);

    socket.emitMessage({ ...snapshot, nodeEpoch: "next" });
    socket.emitMessage({ ...removal, nodeEpoch: "next" });
    const sentAfterRemoval = socket.sent.slice();
    expect(sentAfterRemoval.map((message) => JSON.parse(message))).toContainEqual({
      type: "unsubscribe.session", subId,
    });
    expect(app.session.subscriptionError).toBe("not_found");
    expect(app.session.loading).toBe(false);
    expect(app.session.activeSubId).toBeNull();

    socket.emitMessage({ ...page, index: 1, done: true });
    socket.emitMessage({ ...address, type: "session.subscription_error", code: "not_found" });
    socket.emitMessage({ ...removal, nodeEpoch: "next", seq: seq + 2 });
    expect(app.session.session).toBeNull();
    expect(app.session.getCursor(nodeId, sessionId)).toBeUndefined();
    expect(app.session.openGeneration).toBe(generation + 1);
    expect(app.composer.getDraft("home", sessionId).text).toBe("Keep this draft");
    expect(socket.sent).toEqual(sentAfterRemoval);

    socket.emitClose();
    vi.runOnlyPendingTimers();
    const nextSocket = FakeWebSocket.instances[1];
    nextSocket.emitOpen();
    expect(nextSocket.sent.map((message) => JSON.parse(message).type)).toEqual(["subscribe.shell"]);
    expect(app.session.subscriptionError).toBe("not_found");
    app.destroy();
  });

  it("uses engine session status when Send and Steer receipts arrive after a turn completes", () => {
    const app = createAppStores({
      wsOptions: { WebSocketImpl: FakeWebSocket as unknown as typeof WebSocket },
    });
    app.ws.connect();
    const socket = FakeWebSocket.instances[0];
    socket.emitOpen();

    const nodeId = "work-mac";
    const sessionId = "session-1";
    const nodeEpoch = "epoch-1";
    const root = `${sessionId}:root`;
    const createdAt = "2026-01-01T00:00:00Z";
    const subId = app.session.open(nodeId, sessionId);
    const initial: Session = {
      id: sessionId, title: "Test", harness: "pi", workspaceDir: "/tmp/test",
      status: "idle", queuePaused: false, hasUncertain: false,
      sandboxRestartRequired: false, createdAt, updatedAt: createdAt,
    };
    const summary = (status: Session["status"]) => ({
      ...initial, status, nodeId, queuedCount: 0, pendingDialogsCount: 0,
    });
    socket.emitMessage({
      type: "shell.snapshot", nodeId, nodeEpoch, seq: 10, items: [summary("idle")],
    });
    socket.emitMessage({
      type: "session.snapshot", nodeId, nodeEpoch, subId, sessionId, seq: 10,
      state: {
        session: initial, streams: [], events: [], queue: [], dialogs: [],
        projects: [], sandboxRestartRequired: false,
      },
    });

    let seq = 10;
    const emit = (payload: StreamEvent["payload"], turnId?: string, streamId = root) => {
      socket.emitMessage({
        type: "session.events", nodeId, nodeEpoch, subId, sessionId,
        events: [{ seq: ++seq, sessionId, streamId, turnId, createdAt, payload }],
      });
    };
    const updateShell = (status: Session["status"], hasUncertain = false) => {
      socket.emitMessage({
        type: "shell.delta", nodeId, nodeEpoch, seq,
        upserts: [{ ...summary(status), hasUncertain }], removedIds: [],
      });
    };
    const updateStatus = (status: Session["status"]) => {
      emit({ kind: "session", action: "updated", session: { ...initial, status } }, undefined, "");
      updateShell(status);
    };
    const send = (text: string, deliveryAttemptId: string, turnId: string) => {
      emit({ kind: "message", role: "user", text, deliveryAttemptId, deliveryState: "dispatching" }, turnId);
    };

    send("Start", "send", "turn-1");
    updateStatus("running");
    send("Steer once", "steer-1", "turn-1");
    send("Steer again", "steer-2", "turn-1");
    emit({ kind: "message", role: "assistant", text: "Done" }, "turn-1");
    emit({ kind: "turn", status: "completed" }, "turn-1");
    const statusBeforeEngineUpdate = app.session.session?.status;
    updateStatus("idle");
    emit({ kind: "turn", status: "started", deliveryAttemptId: "send", deliveryState: "delivered" }, "turn-1");
    updateShell("idle");
    expect(app.shell.sessionsByNode[nodeId][0].status).toBe("idle");
    expect(app.session.session?.status).toBe("idle");
    expect(statusBeforeEngineUpdate).toBe("running");

    send("Next", "next", "turn-2");
    updateStatus("running");
    emit({ kind: "turn", status: "started" }, "turn-2");
    emit({ kind: "turn", status: "completed" }, "child-turn", "child-stream");
    emit({ kind: "turn", status: "started", deliveryAttemptId: "steer-1", deliveryState: "delivered" }, "turn-1");
    updateShell("running");
    emit({ kind: "turn", status: "uncertain", deliveryAttemptId: "steer-2", deliveryState: "uncertain" }, "turn-1");
    updateShell("running", true);
    expect(app.shell.sessionsByNode[nodeId][0]).toMatchObject({ status: "running", hasUncertain: true });
    expect(app.session.session?.status).toBe("running");
    expect(app.session.hasUncertain).toBe(true);

    const turns = projectStreamTurns(app.session.events, root);
    expect(turns).toHaveLength(2);
    expect(turns[0]).toMatchObject({
      turnId: "turn-1",
      status: "completed",
      deliveryState: "delivered",
      userMessages: [
        { deliveryState: "delivered" },
        { deliveryState: "delivered" },
        { deliveryState: "uncertain" },
      ],
    });
    expect(turns[1]).toMatchObject({ turnId: "turn-2", status: "started" });
    app.destroy();
  });
});
