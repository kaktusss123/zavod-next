import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { WSServerFrame } from "../../gen/client.js";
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
});
