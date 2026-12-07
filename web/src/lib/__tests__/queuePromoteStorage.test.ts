import { describe, expect, it } from "vitest";
import type { QueuedMessage } from "../../gen/client.js";
import { ApiError } from "../api.js";
import {
  canOfferProcessRestart,
  deduplicateVisibleQueue,
  isRestartRequiredError,
} from "../queuePresentation.js";
import {
  isQueuePromoteRecoveryRecord,
  isValidQueuePromoteVersion,
  validateQueuePromoteFields,
} from "../queuePromoteStorage.js";
import {
  parseSessionCommandRecoveryRecords,
  readSessionCommandRecoveryRecords,
  SESSION_COMMAND_RECOVERY_STORAGE_KEY,
  writeSessionCommandRecoveryRecords,
  type QueuePromoteCommandRecoveryRecord,
} from "../sessionCommandRecoveryStorage.js";
import type { XRayTurn } from "../xray.js";

function makeMemoryStorage() {
  const data = new Map<string, string>();
  return {
    data,
    getItem: (key: string) => data.get(key) ?? null,
    setItem: (key: string, value: string) => {
      data.set(key, value);
    },
    removeItem: (key: string) => {
      data.delete(key);
    },
  };
}

function makeQueued(overrides: Partial<QueuedMessage> = {}): QueuedMessage {
  return {
    id: "q-1",
    sessionId: "sess-1",
    position: 1,
    intakeCommandId: "cmd-intake-1",
    version: 1,
    text: "Check tests",
    state: "queued",
    createdAt: "2026-12-06T00:00:00Z",
    updatedAt: "2026-12-06T00:00:00Z",
    ...overrides,
  };
}

describe("queuePromoteStorage non-private persistence", () => {
  it("persists only allowlisted technical identifiers and strips any extra fields", () => {
    const storage = makeMemoryStorage();
    const recordWithSecret = {
      version: 1 as const,
      kind: "queue_promote" as const,
      nodeId: "node-local",
      sessionId: "sess-1",
      commandId: "cmd-steer-1",
      status: "uncertain" as const,
      expectedTurnId: "turn-7",
      msgId: "q-1",
      msgVersion: 3,
      text: "PRIVATE USER PROMPT",
      attachments: [{ name: "secret.pdf" }],
    } as unknown as QueuePromoteCommandRecoveryRecord;

    expect(
      writeSessionCommandRecoveryRecords(storage, [recordWithSecret]).ok,
    ).toBe(true);
    const raw = storage.data.get(SESSION_COMMAND_RECOVERY_STORAGE_KEY)!;
    expect(raw).not.toContain("PRIVATE USER PROMPT");
    expect(raw).not.toContain("secret.pdf");

    const read = readSessionCommandRecoveryRecords(storage);
    expect(read.kind).toBe("ok");
    if (read.kind === "ok") {
      expect(read.records).toHaveLength(1);
      expect(isQueuePromoteRecoveryRecord(read.records[0])).toBe(true);
      expect(read.records).toEqual([
        {
          version: 1,
          kind: "queue_promote",
          nodeId: "node-local",
          sessionId: "sess-1",
          commandId: "cmd-steer-1",
          status: "uncertain",
          expectedTurnId: "turn-7",
          msgId: "q-1",
          msgVersion: 3,
        },
      ]);
    }
  });

  it("rejects unsafe entity IDs, invalid versions, and clears corrupted storage", () => {
    expect(isValidQueuePromoteVersion(0)).toBe(false);
    expect(isValidQueuePromoteVersion(1.5)).toBe(false);
    expect(isValidQueuePromoteVersion(2)).toBe(true);
    expect(
      validateQueuePromoteFields({
        expectedTurnId: "../evil",
        msgId: "q-1",
        msgVersion: 1,
      }),
    ).toBeNull();

    expect(
      parseSessionCommandRecoveryRecords(
        JSON.stringify([
          {
            version: 1,
            kind: "queue_promote",
            nodeId: "../evil",
            sessionId: "sess-1",
            commandId: "cmd-1",
            status: "uncertain",
            expectedTurnId: "turn-1",
            msgId: "q-1",
            msgVersion: 1,
          },
        ]),
      ),
    ).toBeNull();

    expect(
      parseSessionCommandRecoveryRecords(
        JSON.stringify([
          {
            version: 1,
            kind: "queue_promote",
            nodeId: "node-1",
            sessionId: "sess-1",
            commandId: "cmd-1",
            status: "uncertain",
            expectedTurnId: "turn-1",
            msgId: "q-1",
            msgVersion: 0,
          },
        ]),
      ),
    ).toBeNull();

    const storage = makeMemoryStorage();
    storage.setItem(SESSION_COMMAND_RECOVERY_STORAGE_KEY, "{not-valid-json");
    expect(readSessionCommandRecoveryRecords(storage)).toEqual({
      kind: "corrupted",
      cleared: true,
    });
    expect(storage.data.has(SESSION_COMMAND_RECOVERY_STORAGE_KEY)).toBe(false);
  });
});

describe("queuePresentation deduplication and restart safety", () => {
  it("deduplicates dispatching queue entry already present in history and suppresses duplicate text for uncertain without hiding uncertainty", () => {
    const turns: XRayTurn[] = [
      {
        id: "t-1",
        turnId: "t-1",
        startedAt: "2026-12-06T00:00:01Z",
        status: "started",
        segments: [],
        userMessages: [
          {
            id: "m-1",
            seq: 1,
            role: "user",
            text: "Dispatching prompt",
            createdAt: "2026-12-06T00:00:01Z",
            attachments: [],
            queueMessageId: "q-disp",
            deliveryState: "dispatching",
            streaming: false,
          },
          {
            id: "m-2",
            seq: 2,
            role: "user",
            text: "Uncertain prompt",
            createdAt: "2026-12-06T00:00:02Z",
            attachments: [],
            queueMessageId: "q-unc",
            deliveryState: "uncertain",
            streaming: false,
          },
        ],
        actions: [],
        assistantMessages: [],
        toolCallCount: 0,
        thinkingCount: 0,
        categories: [],
        actionSummary: "",
        hasRunningAction: false,
        hasFailedAction: false,
      },
    ];

    const visible = deduplicateVisibleQueue(
      [
        makeQueued({ id: "q-disp", position: 1, state: "dispatching", text: "Dispatching prompt" }),
        makeQueued({ id: "q-unc", position: 2, state: "uncertain", text: "Uncertain prompt" }),
        makeQueued({ id: "q-wait", position: 3, state: "queued", text: "Waiting prompt" }),
      ],
      turns,
    );

    expect(visible.map((v) => v.message.id)).toEqual(["q-unc", "q-wait"]);
    expect(visible[0].suppressDuplicateText).toBe(true);
    expect(visible[1].suppressDuplicateText).toBe(false);
  });

  it("detects live restart-required errors and refuses unsafe restart during an active turn", () => {
    expect(
      isRestartRequiredError(
        new ApiError(409, "conflict", "restart needed", {
          reason: "restart_required",
        }),
      ),
    ).toBe(true);
    expect(
      isRestartRequiredError(
        new ApiError(409, "conflict", "legacy restart reason", {
          reason: "steer_left_pending_restart_required",
        }),
      ),
    ).toBe(false);
    expect(
      isRestartRequiredError(
        new ApiError(409, "conflict", "version mismatch", {
          reason: "version_conflict",
        }),
      ),
    ).toBe(false);

    expect(canOfferProcessRestart({ status: "idle" }, false, true).allowed).toBe(true);
    expect(canOfferProcessRestart({ status: "interrupted" }, false, true).allowed).toBe(true);
    const runningCheck = canOfferProcessRestart({ status: "running" }, false, true);
    expect(runningCheck.allowed).toBe(false);
    expect(runningCheck.reason).toContain("активный ход");
  });
});
