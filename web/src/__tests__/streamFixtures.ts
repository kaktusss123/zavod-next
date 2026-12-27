import type { Session, Stream, StreamEvent } from "../gen/client.js";

export function makeSession(overrides: Partial<Session> = {}): Session {
  return {
    id: "sess-1",
    title: "Test session",
    harness: "codex",
    workspaceDir: "/tmp/sess-1",
    status: "running",
    queuePaused: false,
    hasUncertain: false,
    sandboxRestartRequired: false,
    createdAt: "2026-12-08T10:00:00.000Z",
    updatedAt: "2026-12-08T10:00:00.000Z",
    ...overrides,
  };
}

export function makeStream(overrides: Partial<Stream> = {}): Stream {
  return {
    id: "sess-1:root",
    sessionId: "sess-1",
    role: "root",
    title: "root",
    harness: "codex",
    status: "running",
    startedAt: "2026-12-08T10:00:00.000Z",
    ...overrides,
  };
}

export function makeEvent(
  seq: number,
  payload: StreamEvent["payload"],
  overrides: Partial<StreamEvent> = {},
): StreamEvent {
  return {
    seq,
    sessionId: "sess-1",
    streamId: "sess-1:root",
    turnId: "turn-1",
    createdAt: "2026-12-08T10:00:00.000Z",
    payload,
    ...overrides,
  };
}
