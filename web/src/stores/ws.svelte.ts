import type { WSClientFrame, WSServerFrame } from "../gen/client.js";

export type WSConnectionStatus =
  | "disconnected"
  | "connecting"
  | "connected"
  | "reconnecting";

export interface WSStoreOptions {
  url?: string;
  WebSocketImpl?: typeof WebSocket;
  baseDelayMs?: number;
  maxDelayMs?: number;
  jitterRatio?: number;
  random?: () => number;
}

export type FrameListener = (frame: WSServerFrame) => void;
export type ConnectListener = () => void;

const WS_OPEN = 1;

function defaultWsUrl(): string {
  if (typeof window === "undefined") {
    return "ws://127.0.0.1:8080/api/ws";
  }
  const protocol = window.location.protocol === "https:" ? "wss:" : "ws:";
  return `${protocol}//${window.location.host}/api/ws`;
}

/**
 * Sole owner of the multiplexed `/api/ws` WebSocket connection.
 * Only the current socket can publish callbacks. A connection token fences
 * scheduled reconnects after a manual reconnect or disconnect.
 */
export class WSStore {
  status = $state<WSConnectionStatus>("disconnected");
  reconnectAttempt = $state(0);
  sessionRevoked = $state(false);
  lastError = $state<string | null>(null);

  private readonly url: string;
  private readonly WebSocketImpl: typeof WebSocket;
  private readonly baseDelayMs: number;
  private readonly maxDelayMs: number;
  private readonly jitterRatio: number;
  private readonly random: () => number;

  private socket: WebSocket | null = null;
  private connToken = 0;
  private reconnectTimer: ReturnType<typeof setTimeout> | null = null;
  private manualDisconnect = false;

  private frameListeners: FrameListener[] = [];
  private connectListeners: ConnectListener[] = [];

  constructor(options: WSStoreOptions = {}) {
    this.url = options.url ?? defaultWsUrl();
    this.WebSocketImpl = options.WebSocketImpl ?? globalThis.WebSocket;
    this.baseDelayMs = options.baseDelayMs ?? 500;
    this.maxDelayMs = options.maxDelayMs ?? 15_000;
    this.jitterRatio = options.jitterRatio ?? 0.2;
    this.random = options.random ?? Math.random;
  }

  onFrame(listener: FrameListener): () => void {
    if (!this.frameListeners.includes(listener)) {
      this.frameListeners.push(listener);
    }
    return () => {
      this.frameListeners = this.frameListeners.filter((l) => l !== listener);
    };
  }

  onConnect(listener: ConnectListener): () => void {
    if (!this.connectListeners.includes(listener)) {
      this.connectListeners.push(listener);
    }
    return () => {
      this.connectListeners = this.connectListeners.filter((l) => l !== listener);
    };
  }

  connect(): void {
    this.clearReconnectTimer();
    this.manualDisconnect = false;
    this.openSocket(this.reconnectAttempt > 0 ? "reconnecting" : "connecting");
  }

  disconnect(): void {
    this.manualDisconnect = true;
    this.clearReconnectTimer();
    this.connToken += 1;
    this.teardownSocket();
    this.status = "disconnected";
    this.reconnectAttempt = 0;
  }

  send(frame: WSClientFrame): boolean {
    if (!this.socket || this.socket.readyState !== WS_OPEN) {
      return false;
    }
    this.socket.send(JSON.stringify(frame));
    return true;
  }

  private openSocket(nextStatus: "connecting" | "reconnecting"): void {
    this.connToken += 1;
    const token = this.connToken;

    this.teardownSocket();
    this.status = nextStatus;

    let ws: WebSocket;
    try {
      ws = new this.WebSocketImpl(this.url);
    } catch (err) {
      this.lastError = err instanceof Error ? err.message : "Failed to open WebSocket";
      this.scheduleReconnect(token);
      return;
    }

    this.socket = ws;

    ws.onopen = () => {
      if (this.socket !== ws) {
        return;
      }
      this.status = "connected";
      this.reconnectAttempt = 0;
      this.lastError = null;
      for (const listener of this.connectListeners) {
        listener();
      }
    };

    ws.onmessage = (event: MessageEvent) => {
      if (this.socket !== ws) {
        return;
      }
      if (typeof event.data !== "string") {
        return;
      }
      let frame: WSServerFrame;
      try {
        frame = JSON.parse(event.data) as WSServerFrame;
      } catch {
        this.lastError = "Malformed WebSocket frame received";
        return;
      }
      for (const listener of this.frameListeners) {
        listener(frame);
      }
    };

    ws.onerror = () => {
      if (this.socket !== ws) {
        return;
      }
      this.lastError = "WebSocket connection error";
    };

    ws.onclose = (event) => {
      if (this.socket !== ws) {
        return;
      }
      this.socket = null;
      if (event?.code === 4001) this.sessionRevoked = true;
      if (this.manualDisconnect || this.sessionRevoked) {
        this.status = "disconnected";
        return;
      }
      this.scheduleReconnect(token);
    };
  }

  private scheduleReconnect(expectedToken: number): void {
    if (this.manualDisconnect || expectedToken !== this.connToken) {
      return;
    }
    this.clearReconnectTimer();
    this.status = "reconnecting";

    const expDelay = Math.min(
      this.maxDelayMs,
      this.baseDelayMs * Math.pow(2, this.reconnectAttempt),
    );
    const jitter = expDelay * this.jitterRatio * (this.random() * 2 - 1);
    const delay = Math.max(50, Math.round(expDelay + jitter));
    this.reconnectAttempt += 1;

    this.reconnectTimer = setTimeout(() => {
      this.reconnectTimer = null;
      if (this.manualDisconnect || expectedToken !== this.connToken) {
        return;
      }
      this.openSocket("reconnecting");
    }, delay);
  }

  private teardownSocket(): void {
    if (!this.socket) {
      return;
    }
    const prev = this.socket;
    this.socket = null;
    prev.onopen = null;
    prev.onmessage = null;
    prev.onerror = null;
    prev.onclose = null;
    try {
      prev.close();
    } catch {
      // Ignore close errors on already-closed sockets.
    }
  }

  private clearReconnectTimer(): void {
    if (this.reconnectTimer !== null) {
      clearTimeout(this.reconnectTimer);
      this.reconnectTimer = null;
    }
  }
}
