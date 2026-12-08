import { describe, expect, it } from "vitest";
import { createMockApi } from "../../components/__tests__/shellFixtures.js";
import type { KeyValueStorage } from "../../lib/firstSendRecoveryStorage.js";
import { createAppStores } from "../app.svelte.js";

function createMemoryStorage(): KeyValueStorage & { readonly map: Map<string, string> } {
  const map = new Map<string, string>();
  return {
    map,
    getItem: (key) => map.get(key) ?? null,
    setItem: (key, value) => { map.set(key, value); },
    removeItem: (key) => { map.delete(key); },
  };
}

describe("createAppStores legacyRecoveryRestoreOnly semantics", () => {
  it("defaults restoreOnly to true when using the default intake-backed API", () => {
    const recoveryStorage = createMemoryStorage();
    const app = createAppStores({ commandRecoveryStorage: recoveryStorage });
    try {
      expect(app.intake.configured).toBe(true);
      expect(app.commandRecovery.upsert({
        version: 1,
        kind: "session_stop",
        nodeId: "n1",
        sessionId: "s1",
        status: "uncertain",
      })).toBe(true);
      expect(recoveryStorage.map.size).toBe(0);
    } finally {
      app.destroy();
    }
  });

  it("defaults restoreOnly to false when a custom API without CommandIntake is injected, and honors explicit override", () => {
    const storageWritable = createMemoryStorage();
    const appWritable = createAppStores({
      api: createMockApi(),
      commandRecoveryStorage: storageWritable,
    });
    try {
      expect(appWritable.intake.configured).toBe(false);
      expect(appWritable.commandRecovery.upsert({
        version: 1,
        kind: "session_stop",
        nodeId: "n1",
        sessionId: "s1",
        status: "uncertain",
      })).toBe(true);
      expect(storageWritable.map.size).toBe(1);
    } finally {
      appWritable.destroy();
    }

    const storageReadonly = createMemoryStorage();
    const appReadonly = createAppStores({
      api: createMockApi(),
      commandRecoveryStorage: storageReadonly,
      legacyRecoveryRestoreOnly: true,
    });
    try {
      expect(appReadonly.commandRecovery.upsert({
        version: 1,
        kind: "session_stop",
        nodeId: "n1",
        sessionId: "s1",
        status: "uncertain",
      })).toBe(true);
      expect(storageReadonly.map.size).toBe(0);
    } finally {
      appReadonly.destroy();
    }
  });
});
