import { describe, expect, it } from "vitest";
import {
  ACTION_GROUP_DEFAULT_STORAGE_KEY,
  applyNodeAliasesToList,
  applyNodeAliasesToMap,
  BUSY_SUBMIT_PREFERENCE_STORAGE_KEY,
  DEFAULT_ACCESS_MODES_STORAGE_KEY,
  NODE_ALIASES_STORAGE_KEY,
  PreferencesStore,
  READING_FONT_STORAGE_KEY,
  type PreferencesStorage,
} from "../preferences.svelte.js";

function createMemoryStorage(initial?: Record<string, string>): PreferencesStorage & {
  data: Map<string, string>;
} {
  const data = new Map<string, string>(Object.entries(initial ?? {}));
  return {
    data,
    getItem: (key) => data.get(key) ?? null,
    setItem: (key, value) => {
      data.set(key, value);
    },
  };
}

describe("PreferencesStore browser preferences, section reset, and concurrent undo", () => {
  it("defaults to steer/collapsed and persists only changed keys", () => {
    const storage = createMemoryStorage();
    const prefs = new PreferencesStore({ storage });

    expect(prefs.busySubmitMode).toBe("steer");
    expect(prefs.actionGroupDefault).toBe("collapsed");
    expect(storage.data.size).toBe(0);

    prefs.setBusySubmitMode("queue");
    expect(prefs.busySubmitMode).toBe("queue");
    expect(storage.data.get(BUSY_SUBMIT_PREFERENCE_STORAGE_KEY)).toBe("queue");
    expect(storage.data.size).toBe(1);

    prefs.setActionGroupDefault("expanded");
    expect(prefs.actionGroupDefault).toBe("expanded");
    expect(storage.data.get(ACTION_GROUP_DEFAULT_STORAGE_KEY)).toBe("expanded");

    const reloaded = new PreferencesStore({ storage });
    expect(reloaded.busySubmitMode).toBe("queue");
    expect(reloaded.actionGroupDefault).toBe("expanded");
  });

  it("falls back to defaults on invalid stored data", () => {
    const storage = createMemoryStorage({
      [BUSY_SUBMIT_PREFERENCE_STORAGE_KEY]: "invalid-mode",
      [ACTION_GROUP_DEFAULT_STORAGE_KEY]: "invalid-group",
    });
    const prefs = new PreferencesStore({ storage });
    expect(prefs.busySubmitMode).toBe("steer");
    expect(prefs.actionGroupDefault).toBe("collapsed");
  });

  it("handles blocked localStorage reads and writes without throwing and reports storageError", () => {
    const blockedStorage: PreferencesStorage = {
      getItem: () => {
        throw new Error("SecurityError");
      },
      setItem: () => {
        throw new Error("QuotaExceededError");
      },
    };
    const prefs = new PreferencesStore({ storage: blockedStorage });
    expect(prefs.busySubmitMode).toBe("steer");
    expect(() => prefs.setBusySubmitMode("queue")).not.toThrow();
    expect(prefs.busySubmitMode).toBe("queue");
    expect(prefs.storageError).not.toBeNull();
  });

  it("resets only modified fields of the target section and protects concurrent tab edits on undo", () => {
    const storage = createMemoryStorage();
    const prefs = new PreferencesStore({ storage });

    prefs.setBusySubmitMode("queue");
    prefs.setActionGroupDefault("expanded");

    const deliveryBatch = prefs.resetSection("delivery");
    expect(deliveryBatch?.changes).toHaveLength(1);
    expect(prefs.busySubmitMode).toBe("steer");
    // Unrelated display section must stay untouched.
    expect(prefs.actionGroupDefault).toBe("expanded");

    // Normal undo restores queue when nothing else modified storage.
    expect(prefs.undoSectionReset(deliveryBatch!)).toEqual({
      restored: ["busySubmitMode"],
      skippedConcurrent: [],
    });
    expect(prefs.busySubmitMode).toBe("queue");

    // Reset again, then simulate another tab concurrently changing busySubmitMode to queue.
    const batch2 = prefs.resetSection("delivery")!;
    expect(prefs.busySubmitMode).toBe("steer");
    storage.setItem(BUSY_SUBMIT_PREFERENCE_STORAGE_KEY, "queue");

    const undoResult = prefs.undoSectionReset(batch2);
    expect(undoResult).toEqual({
      restored: [],
      skippedConcurrent: ["busySubmitMode"],
    });
    // Concurrent edit is preserved and synced rather than clobbered.
    expect(prefs.busySubmitMode).toBe("queue");
  });

  it("persists reading font, harness default access modes, and node aliases with malformed-JSON safety", () => {
    const malformedStorage = createMemoryStorage({
      [READING_FONT_STORAGE_KEY]: "invalid-font",
      [DEFAULT_ACCESS_MODES_STORAGE_KEY]: "null",
      [NODE_ALIASES_STORAGE_KEY]: JSON.stringify({ n1: 123, n2: "  Work Mac  " }),
    });
    const safePrefs = new PreferencesStore({ storage: malformedStorage });
    expect(safePrefs.readingFont).toBe("system");
    expect(safePrefs.harnessDefaultModes).toEqual({});
    expect(safePrefs.nodeAliases).toEqual({ n2: "Work Mac" });

    safePrefs.setReadingFont("mono");
    expect(document.documentElement.style.getPropertyValue("--zavod-reading-font")).toBe(
      "var(--font-mono)",
    );
    safePrefs.setHarnessDefaultMode("agy", "auto");
    safePrefs.setNodeAlias("n1", "Studio Mac", "local-host");

    const reloaded = new PreferencesStore({ storage: malformedStorage });
    expect(reloaded.readingFont).toBe("mono");
    expect(reloaded.harnessDefaultModes).toEqual({ agy: "auto" });
    expect(reloaded.getNodeDisplayName({ nodeId: "n1", name: "local-host" })).toBe(
      "Studio Mac",
    );

    const nodes = [
      {
        nodeId: "n1",
        name: "local-host",
        role: "local" as const,
        state: "online" as const,
        capabilities: [],
      },
    ];
    expect(applyNodeAliasesToList(nodes, reloaded.nodeAliases)[0]?.name).toBe("Studio Mac");
    expect(
      applyNodeAliasesToMap({ n1: nodes[0]! }, reloaded.nodeAliases).n1?.name,
    ).toBe("Studio Mac");
  });

  it("includes readingFont in display reset/undo and harnessDefaultModes in session reset/undo with concurrent-edit safety", () => {
    const storage = createMemoryStorage();
    const prefs = new PreferencesStore({ storage });

    prefs.setReadingFont("sans");
    prefs.setActionGroupDefault("expanded");
    prefs.setHarnessDefaultMode("codex", "full-auto");
    prefs.setHarnessDefaultMode("claude", "plan");

    const displayModified = prefs.getModifiedFieldsForSection("display");
    expect(displayModified.map((f) => f.field)).toEqual([
      "readingFont",
      "actionGroupDefault",
    ]);

    const displayBatch = prefs.resetSection("display")!;
    expect(prefs.readingFont).toBe("system");
    expect(prefs.actionGroupDefault).toBe("collapsed");
    expect(prefs.harnessDefaultModes).toEqual({ codex: "full-auto", claude: "plan" });

    // Simulate concurrent edit to readingFont in another tab while actionGroupDefault stays default.
    storage.setItem(READING_FONT_STORAGE_KEY, "mono");
    const displayUndo = prefs.undoSectionReset(displayBatch);
    expect(displayUndo).toEqual({
      restored: ["actionGroupDefault"],
      skippedConcurrent: ["readingFont"],
    });
    expect(prefs.readingFont).toBe("mono");
    expect(prefs.actionGroupDefault).toBe("expanded");

    // Reset session access modes and undo cleanly.
    const sessionModified = prefs.getModifiedFieldsForSection("session");
    expect(sessionModified.map((f) => f.field)).toEqual(["harnessDefaultModes"]);

    const sessionBatch = prefs.resetSection("session")!;
    expect(prefs.harnessDefaultModes).toEqual({});

    const sessionUndo = prefs.undoSectionReset(sessionBatch);
    expect(sessionUndo).toEqual({
      restored: ["harnessDefaultModes"],
      skippedConcurrent: [],
    });
    expect(prefs.harnessDefaultModes).toEqual({ codex: "full-auto", claude: "plan" });

    // Concurrent edit to harnessDefaultModes protects the newer value.
    const sessionBatch2 = prefs.resetSection("session")!;
    storage.setItem(DEFAULT_ACCESS_MODES_STORAGE_KEY, JSON.stringify({ agy: "auto" }));
    const sessionUndo2 = prefs.undoSectionReset(sessionBatch2);
    expect(sessionUndo2).toEqual({
      restored: [],
      skippedConcurrent: ["harnessDefaultModes"],
    });
    expect(prefs.harnessDefaultModes).toEqual({ agy: "auto" });
  });

  it("supports field-scoped section resets and concurrent-safe single-field undo preserving unrelated map keys", () => {
    const storage = createMemoryStorage();
    const prefs = new PreferencesStore({ storage });

    prefs.setReadingFont("mono");
    prefs.setActionGroupDefault("expanded");

    // Field-scoped reset of actionGroupDefault leaves readingFont untouched.
    expect(
      prefs.getModifiedFieldsForSection("display", ["actionGroupDefault"]).map((f) => f.field),
    ).toEqual(["actionGroupDefault"]);
    const feedBatch = prefs.resetSection("display", ["actionGroupDefault"])!;
    expect(feedBatch.changes.map((c) => c.field)).toEqual(["actionGroupDefault"]);
    expect(prefs.actionGroupDefault).toBe("collapsed");
    expect(prefs.readingFont).toBe("mono");

    // Single-harness undo preserves concurrent edits to a different harness in localStorage.
    prefs.setHarnessDefaultModes({ codex: "default", claude: "plan" });
    prefs.setHarnessDefaultMode("codex", "full-auto");
    storage.setItem(
      DEFAULT_ACCESS_MODES_STORAGE_KEY,
      JSON.stringify({ codex: "full-auto", claude: "auto" }),
    );
    expect(
      prefs.undoFieldChange({
        field: "harnessDefaultMode",
        harness: "codex",
        previousValue: "default",
        expectedValue: "full-auto",
      }),
    ).toEqual({ restored: true, conflict: false });
    expect(prefs.harnessDefaultModes).toEqual({ codex: "default", claude: "auto" });

    // Concurrent edit to the SAME harness refuses to overwrite and syncs external value.
    prefs.setHarnessDefaultMode("codex", "full-auto");
    storage.setItem(
      DEFAULT_ACCESS_MODES_STORAGE_KEY,
      JSON.stringify({ codex: "on-request", claude: "auto" }),
    );
    expect(
      prefs.undoFieldChange({
        field: "harnessDefaultMode",
        harness: "codex",
        previousValue: "default",
        expectedValue: "full-auto",
      }),
    ).toEqual({ restored: false, conflict: true });
    expect(prefs.harnessDefaultModes).toEqual({ codex: "on-request", claude: "auto" });

    // Single-field scalar undo detects external concurrent edit in localStorage.
    prefs.setReadingFont("sans");
    storage.setItem(READING_FONT_STORAGE_KEY, "mono");
    expect(
      prefs.undoFieldChange({
        field: "readingFont",
        previousValue: "mono",
        expectedValue: "sans",
      }),
    ).toEqual({ restored: false, conflict: true });
    expect(prefs.readingFont).toBe("mono");

    // Node alias single-key undo preserves concurrent alias edits for other nodes.
    prefs.setNodeAlias("n1", "Studio", "local");
    storage.setItem(
      NODE_ALIASES_STORAGE_KEY,
      JSON.stringify({ n1: "Studio", n2: "Cloud VM" }),
    );
    expect(
      prefs.undoFieldChange({
        field: "nodeAlias",
        nodeId: "n1",
        defaultName: "local",
        previousValue: "",
        expectedValue: "Studio",
      }),
    ).toEqual({ restored: true, conflict: false });
    expect(prefs.nodeAliases).toEqual({ n2: "Cloud VM" });
  });
});
