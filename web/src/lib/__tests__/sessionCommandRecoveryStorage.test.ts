import { describe, expect, it, vi } from "vitest";
import type { KeyValueStorage } from "../firstSendRecoveryStorage.js";
import {
  SessionCommandRecoveryLedger,
  STORAGE_CORRUPTED_RECOVERY_WARNING,
  STORAGE_TRUNCATED_RECOVERY_WARNING,
  STORAGE_UNAVAILABLE_RECOVERY_WARNING,
} from "../sessionCommandRecoveryLedger.svelte.js";
import {
  makeQueueMutationRecoveryKey,
  parseSessionCommandRecoveryRecords,
  readSessionCommandRecoveryRecords,
  SESSION_COMMAND_RECOVERY_STORAGE_KEY,
  writeSessionCommandRecoveryRecords,
  type QueueMutationCommandRecoveryRecord,
  type SessionCommandRecoveryRecord,
} from "../sessionCommandRecoveryStorage.js";

function withPrivateFields<T extends SessionCommandRecoveryRecord>(
  record: T,
  extra: Record<string, unknown>,
): SessionCommandRecoveryRecord {
  return Object.assign({}, record, extra);
}

function makeQueueMutation(
  overrides: Partial<QueueMutationCommandRecoveryRecord> = {},
): QueueMutationCommandRecoveryRecord {
  return {
    version: 1,
    kind: "queue_edit",
    nodeId: "node-a",
    sessionId: "sess-1",
    msgId: "q-1",
    msgVersion: 2,
    status: "pending",
    ...overrides,
  };
}

function createMemoryStorage(): KeyValueStorage & {
  data: Map<string, string>;
  setItemSpy: ReturnType<typeof vi.fn>;
} {
  const data = new Map<string, string>();
  const setItemSpy = vi.fn((key: string, value: string) => {
    data.set(key, value);
  });
  return {
    data,
    setItemSpy,
    getItem: (key) => data.get(key) ?? null,
    setItem: setItemSpy,
    removeItem: (key) => {
      data.delete(key);
    },
  };
}

describe("sessionCommandRecoveryStorage & SessionCommandRecoveryLedger", () => {
  it("strictly allowlists technical identifiers across all 5 command kinds and strips private payloads", () => {
    const storage = createMemoryStorage();
    const dirtyRecords: SessionCommandRecoveryRecord[] = [
      withPrivateFields(
        {
          version: 1,
          kind: "send",
          nodeId: "node-1",
          sessionId: "sess-1",
          commandId: "cmd-send-1",
          status: "pending",
        },
        {
          text: "SECRET MESSAGE TEXT",
          attachments: [{ name: "payroll.csv", path: "/private/payroll.csv" }],
          error: "raw server stack",
        },
      ),
      withPrivateFields(
        {
          version: 1,
          kind: "queue",
          nodeId: "node-1",
          sessionId: "sess-1",
          commandId: "cmd-queue-1",
          status: "uncertain",
        },
        { text: "QUEUED PRIVATE TEXT" },
      ),
      withPrivateFields(
        {
          version: 1,
          kind: "steer",
          nodeId: "node-1",
          sessionId: "sess-1",
          commandId: "cmd-steer-1",
          expectedTurnId: "turn-9",
          status: "awaiting_sync",
          deliveryAttemptId: "att-9",
        },
        { text: "STEER PRIVATE TEXT" },
      ),
      withPrivateFields(
        {
          version: 1,
          kind: "queue_promote",
          nodeId: "node-1",
          sessionId: "sess-1",
          commandId: "cmd-promote-1",
          expectedTurnId: "turn-9",
          msgId: "q-1",
          msgVersion: 2,
          status: "pending",
        },
        { text: "PROMOTE PRIVATE TEXT" },
      ),
      withPrivateFields(
        {
          version: 1,
          kind: "dialog_respond",
          nodeId: "node-1",
          sessionId: "sess-1",
          commandId: "cmd-dlg-1",
          requestId: "req-1",
          status: "pending",
        },
        {
          answer: { answers: { secret: { answers: ["TOP-SECRET-ANSWER"] } } },
          summaryText: "TOP-SECRET-ANSWER",
        },
      ),
    ];

    expect(writeSessionCommandRecoveryRecords(storage, dirtyRecords).ok).toBe(
      true,
    );
    const raw = storage.data.get(SESSION_COMMAND_RECOVERY_STORAGE_KEY)!;
    expect(raw).not.toContain("SECRET MESSAGE TEXT");
    expect(raw).not.toContain("payroll.csv");
    expect(raw).not.toContain("/private/payroll.csv");
    expect(raw).not.toContain("raw server stack");
    expect(raw).not.toContain("QUEUED PRIVATE TEXT");
    expect(raw).not.toContain("STEER PRIVATE TEXT");
    expect(raw).not.toContain("PROMOTE PRIVATE TEXT");
    expect(raw).not.toContain("TOP-SECRET-ANSWER");

    const parsed = readSessionCommandRecoveryRecords(storage);
    expect(parsed).toEqual({
      kind: "ok",
      records: [
        {
          version: 1,
          kind: "send",
          nodeId: "node-1",
          sessionId: "sess-1",
          commandId: "cmd-send-1",
          status: "pending",
        },
        {
          version: 1,
          kind: "queue",
          nodeId: "node-1",
          sessionId: "sess-1",
          commandId: "cmd-queue-1",
          status: "uncertain",
        },
        {
          version: 1,
          kind: "steer",
          nodeId: "node-1",
          sessionId: "sess-1",
          commandId: "cmd-steer-1",
          expectedTurnId: "turn-9",
          status: "awaiting_sync",
          deliveryAttemptId: "att-9",
        },
        {
          version: 1,
          kind: "queue_promote",
          nodeId: "node-1",
          sessionId: "sess-1",
          commandId: "cmd-promote-1",
          expectedTurnId: "turn-9",
          msgId: "q-1",
          msgVersion: 2,
          status: "pending",
        },
        {
          version: 1,
          kind: "dialog_respond",
          nodeId: "node-1",
          sessionId: "sess-1",
          commandId: "cmd-dlg-1",
          requestId: "req-1",
          status: "pending",
        },
      ],
    });
  });

  it("rejects malformed shapes, unsafe IDs, missing required fields, and unexpected expectedTurnId", () => {
    // steer without expectedTurnId
    expect(
      parseSessionCommandRecoveryRecords(
        JSON.stringify([
          {
            version: 1,
            kind: "steer",
            nodeId: "node-1",
            sessionId: "sess-1",
            commandId: "cmd-1",
            status: "pending",
          },
        ]),
      ),
    ).toBeNull();

    // send with unexpected expectedTurnId
    expect(
      parseSessionCommandRecoveryRecords(
        JSON.stringify([
          {
            version: 1,
            kind: "send",
            nodeId: "node-1",
            sessionId: "sess-1",
            commandId: "cmd-1",
            expectedTurnId: "turn-1",
            status: "pending",
          },
        ]),
      ),
    ).toBeNull();

    // dialog_respond without requestId
    expect(
      parseSessionCommandRecoveryRecords(
        JSON.stringify([
          {
            version: 1,
            kind: "dialog_respond",
            nodeId: "node-1",
            sessionId: "sess-1",
            commandId: "cmd-1",
            status: "pending",
          },
        ]),
      ),
    ).toBeNull();

    // URL scheme injection in commandId
    expect(
      parseSessionCommandRecoveryRecords(
        JSON.stringify([
          {
            version: 1,
            kind: "queue",
            nodeId: "node-1",
            sessionId: "sess-1",
            commandId: "https://evil.test/cmd",
            status: "pending",
          },
        ]),
      ),
    ).toBeNull();
  });

  it("clears corrupted storage honestly and exposes corruptionWarning without silent retries", () => {
    const storage = createMemoryStorage();
    storage.data.set(SESSION_COMMAND_RECOVERY_STORAGE_KEY, "{broken json");

    const ledger = new SessionCommandRecoveryLedger(storage);
    expect(ledger.getAll()).toEqual([]);
    expect(ledger.corruptionWarning).toBe(STORAGE_CORRUPTED_RECOVERY_WARNING);
    expect(ledger.activeWarning).toBe(STORAGE_CORRUPTED_RECOVERY_WARNING);
    expect(storage.data.has(SESSION_COMMAND_RECOVERY_STORAGE_KEY)).toBe(false);

    ledger.dismissWarnings();
    expect(ledger.activeWarning).toBeNull();
  });

  it("warns honestly when storage is unavailable or throws on write, while continuing in memory", () => {
    const throwingStorage: KeyValueStorage = {
      getItem: () => null,
      setItem: () => {
        throw new Error("QuotaExceededError");
      },
      removeItem: () => {},
    };

    const ledger = new SessionCommandRecoveryLedger(throwingStorage);
    expect(ledger.activeWarning).toBeNull();

    const ok = ledger.upsert({
      version: 1,
      kind: "send",
      nodeId: "node-1",
      sessionId: "sess-1",
      commandId: "cmd-1",
      status: "pending",
    });
    expect(ok).toBe(false);
    expect(ledger.storageWarning).toBe(STORAGE_UNAVAILABLE_RECOVERY_WARNING);
    // In-memory state is still tracked cleanly
    expect(ledger.getByKind("send")).toHaveLength(1);
  });

  it("avoids redundant sessionStorage writes when persisted content is unchanged", () => {
    const storage = createMemoryStorage();
    const ledger = new SessionCommandRecoveryLedger(storage);
    const rec: SessionCommandRecoveryRecord = {
      version: 1,
      kind: "send",
      nodeId: "node-1",
      sessionId: "sess-1",
      commandId: "cmd-1",
      status: "pending",
    };

    ledger.upsert(rec);
    expect(storage.setItemSpy).toHaveBeenCalledTimes(1);

    // Identical upsert must not rewrite sessionStorage
    ledger.upsert({ ...rec });
    expect(storage.setItemSpy).toHaveBeenCalledTimes(1);

    // Removing a non-existent command must not touch sessionStorage
    ledger.remove("cmd-missing");
    expect(storage.setItemSpy).toHaveBeenCalledTimes(1);

    // Status change writes once
    ledger.upsert({ ...rec, status: "uncertain" });
    expect(storage.setItemSpy).toHaveBeenCalledTimes(2);
  });

  it("allowlists unkeyed session-control records without commandId or private data and deduplicates by address", () => {
    const storage = createMemoryStorage();
    const dirtyUnkeyed: SessionCommandRecoveryRecord[] = [
      withPrivateFields(
        { version: 1, kind: "session_stop", nodeId: "node-1", sessionId: "sess-1", status: "pending" },
        { commandId: "should-be-stripped", text: "PRIVATE STOP NOTE" },
      ),
      withPrivateFields(
        { version: 1, kind: "session_restart", nodeId: "node-1", sessionId: "sess-1", status: "uncertain" },
        { error: "raw server body" },
      ),
      withPrivateFields(
        { version: 1, kind: "queue_resume", nodeId: "node-2", sessionId: "sess-9", status: "pending" },
        { draft: "SECRET" },
      ),
    ];

    expect(writeSessionCommandRecoveryRecords(storage, dirtyUnkeyed).ok).toBe(true);
    const raw = storage.data.get(SESSION_COMMAND_RECOVERY_STORAGE_KEY)!;
    expect(raw).not.toContain("should-be-stripped");
    expect(raw).not.toContain("PRIVATE STOP NOTE");
    expect(raw).not.toContain("raw server body");
    expect(raw).not.toContain("SECRET");

    expect(readSessionCommandRecoveryRecords(storage)).toEqual({
      kind: "ok",
      records: [
        { version: 1, kind: "session_stop", nodeId: "node-1", sessionId: "sess-1", status: "pending" },
        { version: 1, kind: "session_restart", nodeId: "node-1", sessionId: "sess-1", status: "uncertain" },
        { version: 1, kind: "queue_resume", nodeId: "node-2", sessionId: "sess-9", status: "pending" },
      ],
    });

    // Rejects invalid status for unkeyed record
    expect(
      parseSessionCommandRecoveryRecords(
        JSON.stringify([
          {
            version: 1,
            kind: "session_stop",
            nodeId: "node-1",
            sessionId: "sess-1",
            status: "awaiting_sync",
          },
        ]),
      ),
    ).toBeNull();

    const ledger = new SessionCommandRecoveryLedger(storage);
    expect(ledger.getByKind("session_stop")).toHaveLength(1);
    ledger.removeUnkeyed("session_stop", "node-1", "sess-1");
    expect(ledger.getByKind("session_stop")).toHaveLength(0);
    expect(ledger.getByKind("session_restart")).toHaveLength(1);
  });

  it("allowlists guarded queue_resume cursor identifiers, preserves legacy queue_resume records, and rejects malformed cursor fields", () => {
    const storage = createMemoryStorage();
    const records: SessionCommandRecoveryRecord[] = [
      withPrivateFields(
        {
          version: 1,
          kind: "queue_resume",
          nodeId: "node-1",
          sessionId: "sess-guarded",
          status: "uncertain",
          nodeEpoch: "epoch-7",
          seq: 42,
        },
        { text: "PRIVATE RESUME NOTE" },
      ),
      {
        version: 1,
        kind: "queue_resume",
        nodeId: "node-1",
        sessionId: "sess-legacy",
        status: "uncertain",
      },
    ];

    expect(writeSessionCommandRecoveryRecords(storage, records).ok).toBe(true);
    const raw = storage.data.get(SESSION_COMMAND_RECOVERY_STORAGE_KEY)!;
    expect(raw).not.toContain("PRIVATE RESUME NOTE");

    expect(readSessionCommandRecoveryRecords(storage)).toEqual({
      kind: "ok",
      records: [
        {
          version: 1,
          kind: "queue_resume",
          nodeId: "node-1",
          sessionId: "sess-guarded",
          status: "uncertain",
          nodeEpoch: "epoch-7",
          seq: 42,
        },
        {
          version: 1,
          kind: "queue_resume",
          nodeId: "node-1",
          sessionId: "sess-legacy",
          status: "uncertain",
        },
      ],
    });

    // Rejects partial cursor, seq < 1, or unsafe nodeEpoch
    for (const bad of [
      { version: 1, kind: "queue_resume", nodeId: "node-1", sessionId: "s", status: "pending", nodeEpoch: "e1" },
      { version: 1, kind: "queue_resume", nodeId: "node-1", sessionId: "s", status: "pending", seq: 5 },
      { version: 1, kind: "queue_resume", nodeId: "node-1", sessionId: "s", status: "pending", nodeEpoch: "e1", seq: 0 },
      { version: 1, kind: "queue_resume", nodeId: "node-1", sessionId: "s", status: "pending", nodeEpoch: "https://evil", seq: 3 },
    ]) {
      expect(parseSessionCommandRecoveryRecords(JSON.stringify([bad]))).toBeNull();
    }
  });

  it("allowlists versioned queue_edit and queue_delete markers without private payloads or fake commandIds, isolates by address/kind/version, and promotes pending to uncertain on reload", () => {
    const storage = createMemoryStorage();
    const expected = [
      makeQueueMutation({ kind: "queue_edit", nodeId: "node-a", sessionId: "sess-1", msgId: "q-1", msgVersion: 2, status: "pending" }),
      makeQueueMutation({ kind: "queue_delete", nodeId: "node-a", sessionId: "sess-1", msgId: "q-1", msgVersion: 2, status: "uncertain" }),
      makeQueueMutation({ kind: "queue_edit", nodeId: "node-b", sessionId: "sess-1", msgId: "q-1", msgVersion: 2, status: "uncertain" }),
      makeQueueMutation({ kind: "queue_delete", nodeId: "node-b", sessionId: "sess-2", msgId: "q-2", msgVersion: 1, status: "pending" }),
    ];
    const dirtyInputs: SessionCommandRecoveryRecord[] = [
      withPrivateFields(expected[0], {
        commandId: "fake-key-must-be-stripped",
        text: "PRIVATE EDIT DRAFT",
        error: "raw server body",
      }),
      withPrivateFields(expected[1], { text: "PRIVATE DELETE TEXT" }),
      expected[2],
      expected[3],
    ];

    expect(writeSessionCommandRecoveryRecords(storage, dirtyInputs).ok).toBe(true);
    const raw = storage.data.get(SESSION_COMMAND_RECOVERY_STORAGE_KEY)!;
    for (const leaked of ["fake-key-must-be-stripped", "PRIVATE EDIT DRAFT", "PRIVATE DELETE TEXT", "raw server body"]) {
      expect(raw).not.toContain(leaked);
    }
    expect(readSessionCommandRecoveryRecords(storage)).toEqual({ kind: "ok", records: expected });

    // Rejects malformed queue_edit / queue_delete shapes
    for (const bad of [
      { version: 1, kind: "queue_edit", nodeId: "node-a", sessionId: "sess-1", msgVersion: 1, status: "pending" },
      { version: 1, kind: "queue_delete", nodeId: "node-a", sessionId: "sess-1", msgId: "q-1", status: "pending" },
      { version: 1, kind: "queue_edit", nodeId: "node-a", sessionId: "sess-1", msgId: "q-1", msgVersion: 0, status: "pending" },
      { version: 1, kind: "queue_edit", nodeId: "node-a", sessionId: "sess-1", msgId: "q-1", msgVersion: 1.5, status: "pending" },
      { version: 1, kind: "queue_delete", nodeId: "node-a", sessionId: "sess-1", msgId: "https://evil/q", msgVersion: 1, status: "pending" },
      { version: 1, kind: "queue_edit", nodeId: "node-a", sessionId: "sess-1", msgId: "q-1", msgVersion: 1, status: "awaiting_sync" },
    ]) {
      expect(parseSessionCommandRecoveryRecords(JSON.stringify([bad]))).toBeNull();
    }

    // Reloaded ledger treats pending queue mutations as uncertain and isolates removal/clearSessions
    const ledger = new SessionCommandRecoveryLedger(storage);
    expect(ledger.getByKind("queue_edit").every((r) => r.status === "uncertain")).toBe(true);
    expect(ledger.getByKind("queue_delete").every((r) => r.status === "uncertain")).toBe(true);

    ledger.remove(makeQueueMutationRecoveryKey(expected[0]));
    expect(ledger.getByKind("queue_edit")).toHaveLength(1);
    expect(ledger.getByKind("queue_delete")).toHaveLength(2);

    ledger.clearSessions("node-b", ["sess-1"]);
    expect(ledger.getByKind("queue_edit")).toHaveLength(0);
    expect(ledger.getByKind("queue_delete")).toHaveLength(2);
  });

  it("never lets queue_edit/queue_delete markers silently evict older command kinds from MAX_RECORDS", () => {
    const storage = createMemoryStorage();
    const ledger = new SessionCommandRecoveryLedger(storage);

    for (let i = 1; i <= 128; i += 1) {
      expect(
        ledger.upsert(
          makeQueueMutation({
            kind: i % 2 === 0 ? "queue_edit" : "queue_delete",
            nodeId: "node-1",
            msgId: `q-${i}`,
            msgVersion: 1,
            status: "uncertain",
          }),
        ),
      ).toBe(true);
    }

    // Add older command kinds beyond the 128 cap in mixed order (session_stop before send)
    ledger.upsert({ version: 1, kind: "session_stop", nodeId: "node-1", sessionId: "sess-1", status: "uncertain" });
    ledger.upsert({ version: 1, kind: "send", nodeId: "node-1", sessionId: "sess-1", commandId: "cmd-send-important", status: "uncertain" });
    ledger.upsert({
      version: 1,
      kind: "queue_promote",
      nodeId: "node-1",
      sessionId: "sess-1",
      commandId: "cmd-promote-important",
      expectedTurnId: "turn-1",
      msgId: "q-p",
      msgVersion: 1,
      status: "uncertain",
    });

    expect(ledger.storageWarning).toBe(STORAGE_TRUNCATED_RECOVERY_WARNING);

    const reloaded = new SessionCommandRecoveryLedger(storage);
    const nonMutationKinds = reloaded
      .getAll()
      .filter((r) => r.kind !== "queue_edit" && r.kind !== "queue_delete")
      .map((r) => r.kind);
    expect(nonMutationKinds).toEqual(["session_stop", "send", "queue_promote"]);
    expect(reloaded.getAll()).toHaveLength(128);
  });
});
