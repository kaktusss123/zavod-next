import { describe, expect, it, vi } from "vitest";
import type { KeyValueStorage } from "../firstSendRecoveryStorage.js";
import {
  SessionCommandRecoveryLedger,
  STORAGE_CORRUPTED_RECOVERY_WARNING,
  STORAGE_UNAVAILABLE_RECOVERY_WARNING,
} from "../sessionCommandRecoveryLedger.svelte.js";
import {
  parseSessionCommandRecoveryRecords,
  readSessionCommandRecoveryRecords,
  SESSION_COMMAND_RECOVERY_STORAGE_KEY,
  writeSessionCommandRecoveryRecords,
  type SessionCommandRecoveryRecord,
} from "../sessionCommandRecoveryStorage.js";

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
    const dirtyRecords = [
      {
        version: 1,
        kind: "send",
        nodeId: "node-1",
        sessionId: "sess-1",
        commandId: "cmd-send-1",
        status: "pending",
        text: "SECRET MESSAGE TEXT",
        attachments: [{ name: "payroll.csv", path: "/private/payroll.csv" }],
        error: "raw server stack",
      },
      {
        version: 1,
        kind: "queue",
        nodeId: "node-1",
        sessionId: "sess-1",
        commandId: "cmd-queue-1",
        status: "uncertain",
        text: "QUEUED PRIVATE TEXT",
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
        text: "STEER PRIVATE TEXT",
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
        text: "PROMOTE PRIVATE TEXT",
      },
      {
        version: 1,
        kind: "dialog_respond",
        nodeId: "node-1",
        sessionId: "sess-1",
        commandId: "cmd-dlg-1",
        requestId: "req-1",
        status: "pending",
        answer: { answers: { secret: { answers: ["TOP-SECRET-ANSWER"] } } },
        summaryText: "TOP-SECRET-ANSWER",
      },
    ] as unknown as SessionCommandRecoveryRecord[];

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
    const dirtyUnkeyed = [
      {
        version: 1,
        kind: "session_stop",
        nodeId: "node-1",
        sessionId: "sess-1",
        status: "pending",
        commandId: "should-be-stripped",
        text: "PRIVATE STOP NOTE",
      },
      {
        version: 1,
        kind: "session_restart",
        nodeId: "node-1",
        sessionId: "sess-1",
        status: "uncertain",
        error: "raw server body",
      },
      {
        version: 1,
        kind: "queue_resume",
        nodeId: "node-2",
        sessionId: "sess-9",
        status: "pending",
        draft: "SECRET",
      },
    ] as unknown as SessionCommandRecoveryRecord[];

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
    const records = [
      {
        version: 1,
        kind: "queue_resume",
        nodeId: "node-1",
        sessionId: "sess-guarded",
        status: "uncertain",
        nodeEpoch: "epoch-7",
        seq: 42,
        text: "PRIVATE RESUME NOTE",
      },
      {
        version: 1,
        kind: "queue_resume",
        nodeId: "node-1",
        sessionId: "sess-legacy",
        status: "uncertain",
      },
    ] as unknown as SessionCommandRecoveryRecord[];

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
});
