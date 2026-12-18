import {
  createApiClient,
  type ErrorCode,
  type StreamEventPayload,
  type WSClientFrame,
  type WSServerFrame,
} from "./client.js";

function assertNever(value: never): never {
  throw new Error(`Unexpected variant: ${String(value)}`);
}

// Exhaustive compile-time check of all 9 StreamEventPayload variants.
export function describeStreamEvent(payload: StreamEventPayload): string {
  switch (payload.kind) {
    case "message":
      return `${payload.role}:${payload.text}`;
    case "thinking":
      return payload.text;
    case "tool_call":
      return `${payload.name}:${payload.status}`;
    case "turn":
      return payload.status;
    case "stream":
      return `${payload.stream.role}:${payload.stream.id}`;
    case "dialog":
      return `${payload.dialog.requestId}:${payload.dialog.state}`;
    case "queue":
      return `${payload.action}:${String(payload.queuePaused)}`;
    case "session":
      return payload.action;
    case "plan":
      return `${payload.entries.length}`;
    case "compaction":
      return `${payload.tokensBefore ?? 0}:${payload.tokensAfter ?? 0}`;
    case "context":
      return `${payload.contextUsed}:${payload.contextLimit}`;
    case "handoff":
      return `${payload.fromHarness}->${payload.toHarness}:${payload.strategy}`;
    default:
      return assertNever(payload);
  }
}

// Exhaustive compile-time check of WS client frames.
export function describeClientFrame(frame: WSClientFrame): string {
  switch (frame.type) {
    case "subscribe.shell":
      return Object.keys(frame.cursors).join(",");
    case "subscribe.session":
      return `${frame.subId}:${frame.nodeId}:${frame.sessionId}`;
    case "session.history_ack":
    case "unsubscribe.session":
      return frame.subId;
    default:
      return assertNever(frame);
  }
}

// Exhaustive compile-time check of WS server frames.
export function describeServerFrame(frame: WSServerFrame): string {
  switch (frame.type) {
    case "shell.snapshot":
      return `${frame.nodeId}@${frame.seq}:${frame.items.length}`;
    case "shell.delta":
      return `${frame.nodeId}@${frame.seq}:+${frame.upserts.length}/-${frame.removedIds.length}`;
    case "node.status":
      return `${frame.nodeId}:${frame.state}`;
    case "node.update":
      return `${frame.nodeId}:${frame.status.state}:${frame.status.channel}`;
    case "node.project_clones":
      return `${frame.nodeId}:${frame.jobs.length}`;
    case "node.capabilities":
      return `${frame.nodeId}:${frame.capabilities.length}`;
    case "session.title_state":
      return `${frame.nodeId}:${frame.sessionId}:${String(frame.generating)}`;
    case "session.history":
    case "session.snapshot":
      return `${frame.subId}@${frame.seq}`;
    case "session.events":
      return `${frame.subId}:${frame.events.length}`;
    case "session.resync_required":
      return `${frame.subId}:${frame.reason}`;
    case "session.subscription_error":
      return `${frame.subId}:${frame.nodeId}:${frame.sessionId}:${frame.code}`;
    default:
      return assertNever(frame);
  }
}

// Compile-time check of openapi-fetch REST client & 503/502/409 error codes.
export async function smokeRestCalls(): Promise<ErrorCode | undefined> {
  const client = createApiClient({ baseUrl: "http://127.0.0.1:8080" });
  const res = await client.POST("/api/nodes/{nodeId}/sessions/{id}/input", {
    params: {
      path: { nodeId: "work-mac", id: "sess-1" },
      header: { "Idempotency-Key": "cmd-uuidv7" },
    },
    body: {
      mode: "send",
      text: "hello",
    },
  });
  return res.error?.code;
}
