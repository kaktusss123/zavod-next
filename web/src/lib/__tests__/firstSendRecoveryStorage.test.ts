import { describe, expect, it } from "vitest";
import {
  clearFirstSendRecoveryRecord,
  FIRST_SEND_RECOVERY_STORAGE_KEY,
  isSafeEntityId,
  readFirstSendRecoveryRecord,
  resolveDefaultSessionStorage,
  resolveStorage,
  writeFirstSendRecoveryRecord,
  type FirstSendRecoveryRecord,
  type KeyValueStorage,
} from "../firstSendRecoveryStorage.js";

function createMemoryStorage(): KeyValueStorage & { data: Map<string, string> } {
  const data = new Map<string, string>();
  return {
    data,
    getItem(key: string) {
      return data.get(key) ?? null;
    },
    setItem(key: string, value: string) {
      data.set(key, value);
    },
    removeItem(key: string) {
      data.delete(key);
    },
  };
}

describe("firstSendRecoveryStorage", () => {
  it("validates entity IDs against injection without arbitrary length caps", () => {
    expect(isSafeEntityId("work-mac")).toBe(true);
    expect(isSafeEntityId("0195a3b0-1234-7abc-8def-0123456789ab")).toBe(true);
    expect(isSafeEntityId("node_1.local")).toBe(true);
    expect(isSafeEntityId(`node-${"a".repeat(200)}`)).toBe(true);

    for (const unsafe of [
      "",
      "https://evil.example/api",
      "javascript:alert(1)",
      "../other-node",
      "node/sub",
      "node\\sub",
      "node?x=1",
      "node#frag",
      "node%2Fsub",
      ".hidden",
      "has space",
      "bad\nid",
    ]) {
      expect(isSafeEntityId(unsafe)).toBe(false);
    }
  });

  it("serializes strictly allowlisted technical fields without arbitrary upload count caps", () => {
    const storage = createMemoryStorage();
    const manyUploads = Array.from({ length: 120 }, (_, i) => ({
      attachmentId: `up-${i + 1}`,
      state: i === 0 ? ("accepted" as const) : ("pending" as const),
      fileName: "secret.pdf",
      bytes: "abc",
    }));
    const recordWithExtra = {
      version: 1 as const,
      nodeId: "work-mac",
      supportsRecovery: true,
      createCommandId: "cmd-create-1",
      sessionId: "sess-1",
      uploads: manyUploads,
      inputCommandId: "cmd-in-1",
      inputAccepted: false,
      text: "Top secret prompt",
      title: "Private title",
      projectPaths: ["/Users/alice/secret-repo"],
      token: "bearer-xyz",
      error: "/internal/path/failure",
    } as unknown as FirstSendRecoveryRecord;

    expect(writeFirstSendRecoveryRecord(storage, recordWithExtra)).toBe(true);
    const raw = storage.data.get(FIRST_SEND_RECOVERY_STORAGE_KEY)!;
    expect(raw).not.toContain("Top secret prompt");
    expect(raw).not.toContain("Private title");
    expect(raw).not.toContain("/Users/alice");
    expect(raw).not.toContain("secret.pdf");
    expect(raw).not.toContain("bearer-xyz");
    expect(raw).not.toContain("/internal/path");

    const parsed = readFirstSendRecoveryRecord(storage);
    expect(parsed.kind).toBe("ok");
    if (parsed.kind === "ok") {
      expect(parsed.record.uploads).toHaveLength(120);
      expect(parsed.record.uploads[0]).toEqual({
        attachmentId: "up-1",
        state: "accepted",
      });
    }
  });

  it("handles empty and corrupted records safely by clearing invalid entries", () => {
    const storage = createMemoryStorage();
    expect(readFirstSendRecoveryRecord(storage)).toEqual({ kind: "empty" });

    storage.setItem(FIRST_SEND_RECOVERY_STORAGE_KEY, "   ");
    expect(readFirstSendRecoveryRecord(storage)).toEqual({ kind: "empty" });

    const corruptedPayloads = [
      "{not-json",
      JSON.stringify({ version: 2, nodeId: "n1" }),
      JSON.stringify({
        version: 1,
        nodeId: "https://evil.example",
        supportsRecovery: true,
        createCommandId: "c1",
        sessionId: null,
        uploads: [],
        inputCommandId: null,
        inputAccepted: false,
      }),
      JSON.stringify({
        version: 1,
        nodeId: "n1",
        supportsRecovery: true,
        createCommandId: "c1",
        sessionId: null,
        uploads: [],
        inputCommandId: "in-1",
        inputAccepted: false,
      }),
      JSON.stringify({
        version: 1,
        nodeId: "n1",
        supportsRecovery: true,
        createCommandId: "c1",
        sessionId: "s1",
        uploads: [
          { attachmentId: "u1", state: "accepted" },
          { attachmentId: "u1", state: "pending" },
        ],
        inputCommandId: null,
        inputAccepted: false,
      }),
    ];

    for (const bad of corruptedPayloads) {
      storage.setItem(FIRST_SEND_RECOVERY_STORAGE_KEY, bad);
      expect(readFirstSendRecoveryRecord(storage)).toEqual({ kind: "corrupted", cleared: true });
      expect(storage.getItem(FIRST_SEND_RECOVERY_STORAGE_KEY)).toBeNull();
    }
  });

  it("clears via empty string fallback when removeItem throws and reports failure when both fail", () => {
    const backing = createMemoryStorage();
    backing.setItem("foreign.key", "keep");
    backing.setItem(FIRST_SEND_RECOVERY_STORAGE_KEY, "{bad");
    const noRemoveStorage: KeyValueStorage = {
      getItem: (key) => backing.getItem(key),
      setItem: (key, value) => backing.setItem(key, value),
      removeItem: () => {
        throw new Error("DeleteDenied");
      },
    };
    expect(clearFirstSendRecoveryRecord(noRemoveStorage)).toBe(true);
    expect(backing.getItem(FIRST_SEND_RECOVERY_STORAGE_KEY)).toBe("");
    expect(backing.getItem("foreign.key")).toBe("keep");
    expect(readFirstSendRecoveryRecord(noRemoveStorage)).toEqual({ kind: "empty" });

    backing.setItem(FIRST_SEND_RECOVERY_STORAGE_KEY, "{bad");
    const lockedStorage: KeyValueStorage = {
      getItem: (key) => backing.getItem(key),
      setItem: () => {
        throw new Error("QuotaExceededError");
      },
      removeItem: () => {
        throw new Error("DeleteDenied");
      },
    };
    expect(clearFirstSendRecoveryRecord(lockedStorage)).toBe(false);
    expect(readFirstSendRecoveryRecord(lockedStorage)).toEqual({
      kind: "corrupted",
      cleared: false,
    });
  });

  it.each(["integrity_conflict", "reattached_uncertain"] as const)(
    "persists %s state without file metadata and rejects it when sessionId is null",
    (state) => {
      const storage = createMemoryStorage();
      const record: FirstSendRecoveryRecord = {
        version: 1,
        nodeId: "work-mac",
        supportsRecovery: true,
        createCommandId: "c-1",
        sessionId: "sess-1",
        uploads: [{ attachmentId: "up-1", state }],
        inputCommandId: null,
        inputAccepted: false,
      };
      expect(writeFirstSendRecoveryRecord(storage, record)).toBe(true);
      expect(readFirstSendRecoveryRecord(storage)).toEqual({ kind: "ok", record });

      storage.setItem(
        FIRST_SEND_RECOVERY_STORAGE_KEY,
        JSON.stringify({ ...record, sessionId: null }),
      );
      expect(readFirstSendRecoveryRecord(storage)).toEqual({ kind: "corrupted", cleared: true });
    },
  );

  it.each(["opaque", "confirmed"] as const)(
    "persists createConflict=%s only when sessionId is null and rejects invalid combinations",
    (createConflict) => {
      const storage = createMemoryStorage();
      const record: FirstSendRecoveryRecord = {
        version: 1,
        nodeId: "work-mac",
        supportsRecovery: true,
        createCommandId: "c-1",
        sessionId: null,
        createConflict,
        uploads: [],
        inputCommandId: null,
        inputAccepted: false,
      };
      expect(writeFirstSendRecoveryRecord(storage, record)).toBe(true);
      expect(readFirstSendRecoveryRecord(storage)).toEqual({ kind: "ok", record });

      storage.setItem(
        FIRST_SEND_RECOVERY_STORAGE_KEY,
        JSON.stringify({ ...record, sessionId: "sess-1" }),
      );
      expect(readFirstSendRecoveryRecord(storage)).toEqual({ kind: "corrupted", cleared: true });

      storage.setItem(
        FIRST_SEND_RECOVERY_STORAGE_KEY,
        JSON.stringify({ ...record, createConflict: "other" }),
      );
      expect(readFirstSendRecoveryRecord(storage)).toEqual({ kind: "corrupted", cleared: true });
    },
  );

  it("distinguishes empty from unreadable storage and resolves custom vs default storage", () => {
    expect(readFirstSendRecoveryRecord(null)).toEqual({ kind: "unreadable" });
    const throwingRead: KeyValueStorage = {
      getItem: () => {
        throw new Error("SecurityError");
      },
      setItem: () => {},
      removeItem: () => {},
    };
    expect(readFirstSendRecoveryRecord(throwingRead)).toEqual({ kind: "unreadable" });
    expect(resolveStorage(null)).toEqual({ kind: "unavailable" });
    const mem = createMemoryStorage();
    expect(resolveStorage(mem)).toEqual({ kind: "ok", storage: mem });
  });

  it("distinguishes missing sessionStorage from a throwing globalThis.sessionStorage getter", () => {
    const origDesc = Object.getOwnPropertyDescriptor(globalThis, "sessionStorage");
    try {
      Object.defineProperty(globalThis, "sessionStorage", {
        configurable: true,
        get() {
          throw new Error("SecurityError");
        },
      });
      expect(resolveDefaultSessionStorage()).toEqual({ kind: "error" });

      Object.defineProperty(globalThis, "sessionStorage", {
        configurable: true,
        value: undefined,
      });
      expect(resolveDefaultSessionStorage()).toEqual({ kind: "unavailable" });
    } finally {
      if (origDesc) {
        Object.defineProperty(globalThis, "sessionStorage", origDesc);
      } else {
        delete (globalThis as { sessionStorage?: Storage }).sessionStorage;
      }
    }
  });
});
