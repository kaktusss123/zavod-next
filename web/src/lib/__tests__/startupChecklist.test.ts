import { describe, expect, it } from "vitest";
import type { Session } from "../../gen/client.js";
import type { FirstSendAttempt, FirstSendFile } from "../firstSendState.js";
import {
  buildDraftStartupChecklist,
  buildLiveSessionStartupChecklist,
  buildStartupChecklist,
} from "../startupChecklist.js";
import type { XRayTurn } from "../xray.js";

function makeSession(overrides: Partial<Session> = {}): Session {
  return {
    id: "sess-1",
    title: "Test",
    harness: "agy",
    workspaceDir: "/tmp/sess-1",
    status: "idle",
    queuePaused: false,
    hasUncertain: false,
    sandboxRestartRequired: false,
    createdAt: "2026-12-11T19:00:00Z",
    updatedAt: "2026-12-11T19:00:00Z",
    ...overrides,
  };
}

function makeTurn(overrides: Partial<XRayTurn> = {}): XRayTurn {
  return {
    id: "turn-1",
    turnId: "turn-1",
    streamId: "sess-1:root",
    status: "running",
    deliveryState: "dispatching",
    startedAt: "2026-12-11T19:00:00Z",
    userMessages: [
      {
        id: "msg-1",
        seq: 1,
        role: "user",
        createdAt: "2026-12-11T19:00:00Z",
        text: "Hello",
        attachments: [],
        deliveryState: "dispatching",
        inputMode: "send",
        streaming: false,
      },
    ],
    assistantMessages: [],
    actions: [],
    segments: [],
    ...overrides,
  } as XRayTurn;
}

describe("startupChecklist", () => {
  it("tracks create, upload, harness launch, and prompt delivery steps in order", () => {
    const uploadingFile: FirstSendFile = {
      attachmentId: "att-1",
      file: null,
      ref: null,
      status: "uploading",
      issue: null,
    };
    const attempt: FirstSendAttempt = {
      nodeId: "node-1",
      createCommandId: "cmd-1",
      createRequest: { harness: "agy", projectPaths: ["/repo/a"] },
      sessionId: "sess-1",
      createUncertain: false,
      createConflict: null,
      input: { kind: "idle" },
      issue: null,
    };

    const steps = buildDraftStartupChecklist(attempt, "agy", 1, [uploadingFile]);
    expect(steps).not.toBeNull();
    expect(steps!.map((s) => [s.id, s.status, s.label, s.detail])).toEqual([
      ["prepare-session", "done", "Подготовка сессии и рабочего пространства", "1 проект"],
      ["upload-attachments", "active", "Загрузка вложений", "0 из 1"],
      ["launch-harness", "pending", "Запуск процесса Antigravity", undefined],
      ["deliver-prompt", "pending", "Передача сообщения агенту", undefined],
    ]);
  });

  it("advances from launching harness to waiting for response once nativeSessionId or delivered arrives", () => {
    const launching = buildLiveSessionStartupChecklist(
      makeSession({ status: "idle", nativeSessionId: undefined }),
      [makeTurn({ deliveryState: "dispatching" })],
      1,
      0,
    );
    expect(launching?.map((s) => [s.id, s.status])).toEqual([
      ["prepare-session", "done"],
      ["launch-harness", "active"],
      ["deliver-prompt", "pending"],
    ]);

    const delivered = buildLiveSessionStartupChecklist(
      makeSession({ status: "running", nativeSessionId: "native-123" }),
      [makeTurn({ deliveryState: "delivered" })],
      1,
      0,
    );
    expect(delivered?.map((s) => [s.id, s.status, s.label])).toEqual([
      ["prepare-session", "done", "Подготовка сессии и рабочего пространства"],
      ["launch-harness", "done", "Запуск процесса Antigravity"],
      ["deliver-prompt", "active", "Ожидание первого ответа"],
    ]);
  });

  it("hides checklist once agent produces thinking, tool calls, messages, dialogs, or turn finishes", () => {
    expect(
      buildLiveSessionStartupChecklist(
        makeSession({ status: "running", nativeSessionId: "native-1" }),
        [
          makeTurn({
            deliveryState: "delivered",
            actions: [
              {
                kind: "thinking",
                id: "th-1",
                seq: 2,
                text: "Analyzing",
                finished: false,
                createdAt: "2026-12-11T19:00:01Z",
              },
            ],
          }),
        ],
        0,
        0,
      ),
    ).toBeNull();

    expect(
      buildLiveSessionStartupChecklist(
        makeSession({ status: "waiting_input", nativeSessionId: "native-1" }),
        [makeTurn({ deliveryState: "delivered" })],
        0,
        1,
      ),
    ).toBeNull();

    expect(
      buildStartupChecklist({
        harness: "codex",
        projectCount: 0,
        sessionCreated: true,
        uploadTotal: 0,
        uploadAccepted: 0,
        sessionLoaded: true,
        hasAgentActivity: false,
        terminal: true,
      }),
    ).toBeNull();
  });
});
