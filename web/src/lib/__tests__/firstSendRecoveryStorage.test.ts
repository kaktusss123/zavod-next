import { describe, expect, it } from "vitest";
import {
  FIRST_SEND_RECOVERY_STORAGE_KEY,
  isSafeEntityId,
  probeStorageAvailability,
  readFirstSendRecoveryRecord,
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
      expect(readFirstSendRecoveryRecord(storage)).toEqual({ kind: "corrupted" });
      expect(storage.getItem(FIRST_SEND_RECOVERY_STORAGE_KEY)).toBeNull();
    }
  });

  it("detects unavailable or throwing storage before any write", () => {
    expect(probeStorageAvailability(null)).toBe(false);
    const throwingStorage: KeyValueStorage = {
      getItem: () => null,
      setItem: () => {
        throw new Error("SecurityError");
      },
      removeItem: () => {},
    };
    expect(probeStorageAvailability(throwingStorage)).toBe(false);
    expect(probeStorageAvailability(createMemoryStorage())).toBe(true);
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
      expect(readFirstSendRecoveryRecord(storage)).toEqual({ kind: "corrupted" });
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
      expect(readFirstSendRecoveryRecord(storage)).toEqual({ kind: "corrupted" });

      storage.setItem(
        FIRST_SEND_RECOVERY_STORAGE_KEY,
        JSON.stringify({ ...record, createConflict: "other" }),
      );
      expect(readFirstSendRecoveryRecord(storage)).toEqual({ kind: "corrupted" });
    },
  );
});
