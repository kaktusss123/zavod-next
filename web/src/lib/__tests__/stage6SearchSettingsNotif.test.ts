import { describe, expect, it, vi } from "vitest";
import type { NodeInfo, Schemas, SessionSummary } from "../../gen/client.js";
import { ApiError } from "../api.js";
import { BackgroundNotificationTracker } from "../backgroundNotifications.js";
import { buildSearchPaletteResults } from "../searchPalette.js";
import {
  PreferencesStore,
  type NodeSettingsSyncApi,
  type PreferencesStorage,
} from "../../stores/preferences.svelte.js";
import { LayoutStore } from "../../stores/layout.svelte.js";
import { parseCleanPath } from "../toolPresentation.js";

function createMemoryStorage(): PreferencesStorage & { map: Map<string, string> } {
  const map = new Map<string, string>();
  return {
    map,
    getItem(key: string): string | null {
      return map.get(key) ?? null;
    },
    setItem(key: string, value: string): void {
      map.set(key, value);
    },
  };
}

function makeNode(overrides: Partial<NodeInfo> = {}): NodeInfo {
  return {
    nodeId: "node-local",
    name: "Local Mac",
    role: "local",
    state: "online",
    capabilities: [],
    supportsServerSearch: true,
    supportsNodeSettings: true,
    ...overrides,
  };
}

function makeSummary(overrides: Partial<SessionSummary> = {}): SessionSummary {
  return {
    id: "sess-1",
    nodeId: "node-local",
    title: "Refactor auth",
    harness: "codex",
    status: "idle",
    queuePaused: false,
    queuedCount: 0,
    hasUncertain: false,
    pendingDialogsCount: 0,
    createdAt: "2026-12-12T00:00:00Z",
    updatedAt: "2026-12-12T00:00:00Z",
    ...overrides,
  };
}

describe("Stage 6 — Server FTS5 search palette merging", () => {
  it("merges unopened and archived FTS5 server hits with phraseJump snippets", () => {
    const node = makeNode();
    const openSess = makeSummary({ id: "sess-open", title: "Alpha work" });
    const archivedSess = makeSummary({
      id: "sess-arch",
      title: "Old deployment",
      archivedAt: "2026-12-11T00:00:00Z",
    });
    const hits: Schemas["SessionSearchHit"][] = [
      {
        nodeId: "node-local",
        sessionId: "sess-open",
        title: "Alpha work",
        harness: "codex",
        status: "idle",
        archived: false,
        seq: 12,
        role: "assistant",
        snippet: "Found unique FtsNeedleToken inside response",
        updatedAt: "2026-12-12T00:00:00Z",
      },
      {
        nodeId: "node-local",
        sessionId: "sess-arch",
        title: "Old deployment",
        harness: "codex",
        status: "idle",
        archived: true,
        seq: 4,
        role: "user",
        snippet: "Please check FtsNeedleToken in logs",
        updatedAt: "2026-12-11T00:00:00Z",
      },
    ];

    const res = buildSearchPaletteResults({
      query: "FtsNeedleToken",
      nodeFilter: "all",
      nodes: [node],
      sessionsByNode: { "node-local": [openSess, archivedSess] },
      wsConnected: true,
      nodeSummarySynced: { "node-local": true },
      recentSessionKeys: [],
      serverHits: hits,
      serverSearchLoading: false,
    });

    const sessionItems = res.items.filter((i) => i.kind === "session");
    expect(sessionItems).toHaveLength(2);
    expect(sessionItems[0]!.sessionId).toBe("sess-open");
    expect(sessionItems[0]!.phraseJump?.area).toBe("assistant");
    expect(sessionItems[0]!.phraseJump?.snippet).toContain("FtsNeedleToken");
    expect(sessionItems[1]!.sessionId).toBe("sess-arch");
    expect(sessionItems[1]!.archived).toBe(true);
    expect(sessionItems[1]!.phraseJump?.area).toBe("user");
    expect(res.scopeNotice).toContain("по сообщениям");
  });

  it("respects nodeFilter when merging FTS5 server hits", () => {
    const nodeA = makeNode({ nodeId: "node-a", name: "Node A" });
    const nodeB = makeNode({ nodeId: "node-b", name: "Node B", role: "node" });
    const hits: Schemas["SessionSearchHit"][] = [
      {
        nodeId: "node-b",
        sessionId: "sess-b",
        title: "Remote task",
        harness: "pi",
        status: "idle",
        archived: false,
        seq: 7,
        role: "assistant",
        snippet: "RemoteNeedle match",
        updatedAt: "2026-12-12T00:00:00Z",
      },
    ];

    const res = buildSearchPaletteResults({
      query: "RemoteNeedle",
      nodeFilter: "node-a",
      nodes: [nodeA, nodeB],
      sessionsByNode: { "node-a": [], "node-b": [] },
      wsConnected: true,
      nodeSummarySynced: { "node-a": true, "node-b": true },
      recentSessionKeys: [],
      serverHits: hits,
    });

    expect(res.items.filter((i) => i.kind === "session")).toHaveLength(0);
  });
});

describe("Stage 6 — BackgroundNotificationTracker", () => {
  it("does not fire on initial baseline, then fires on hidden transitions into waiting_input or error", () => {
    const tracker = new BackgroundNotificationTracker();
    // Initial baseline seed even when hidden and already in error must not spam.
    expect(
      tracker.evaluate([makeSummary({ id: "s1", status: "error" })], {
        isDocumentHidden: true,
        enabled: true,
        isSnoozed: () => false,
      }),
    ).toEqual([]);

    // Running -> waiting_input while hidden fires waiting_input.
    const running = makeSummary({ id: "s2", status: "running" });
    expect(
      tracker.evaluate([running], {
        isDocumentHidden: false,
        enabled: true,
        isSnoozed: () => false,
      }),
    ).toEqual([]);

    const attention = tracker.evaluate(
      [
        makeSummary({
          id: "s2",
          status: "waiting_input",
          pendingDialogsCount: 1,
        }),
      ],
      {
        isDocumentHidden: true,
        enabled: true,
        isSnoozed: () => false,
      },
    );
    expect(attention).toHaveLength(1);
    expect(attention[0]!.kind).toBe("waiting_input");
    expect(attention[0]!.sessionId).toBe("s2");

    // Repeated evaluate with same state does not re-fire.
    expect(
      tracker.evaluate(
        [
          makeSummary({
            id: "s2",
            status: "waiting_input",
            pendingDialogsCount: 1,
          }),
        ],
        {
          isDocumentHidden: true,
          enabled: true,
          isSnoozed: () => false,
        },
      ),
    ).toEqual([]);

    // Transition to error while visible does NOT fire.
    expect(
      tracker.evaluate([makeSummary({ id: "s2", status: "error" })], {
        isDocumentHidden: false,
        enabled: true,
        isSnoozed: () => false,
      }),
    ).toEqual([]);
  });

  it("skips archived and snoozed sessions", () => {
    const tracker = new BackgroundNotificationTracker();
    tracker.evaluate(
      [
        makeSummary({ id: "s-arch", status: "running" }),
        makeSummary({ id: "s-snooze", status: "running" }),
      ],
      {
        isDocumentHidden: true,
        enabled: true,
        isSnoozed: () => false,
      },
    );

    const events = tracker.evaluate(
      [
        makeSummary({
          id: "s-arch",
          status: "error",
          archivedAt: "2026-12-12T00:00:00Z",
        }),
        makeSummary({ id: "s-snooze", status: "waiting_input" }),
      ],
      {
        isDocumentHidden: true,
        enabled: true,
        isSnoozed: (_nodeId, sessionId) => sessionId === "s-snooze",
      },
    );
    expect(events).toEqual([]);
  });
});

describe("Stage 6 — PreferencesStore server sync, feed width, and permission rules", () => {
  it("hydrates versioned node settings, serializes updates with CAS version, and surfaces 409 conflict", async () => {
    const storage = createMemoryStorage();
    const prefs = new PreferencesStore({ storage });

    let serverVersion = 2;
    let serverSettings: Schemas["NodeSettings"] = {
      busySubmitMode: "queue",
      actionGroupDefault: "expanded",
      readingFont: "mono",
      feedColumnWidth: "wide",
      notificationsEnabled: true,
      notificationsSound: false,
      harnessDefaultModes: { codex: "suggest" },
      permissionRules: {
        codex: { allow: ["git status*"], deny: ["rm -rf*"] },
      },
    };
    let forceConflict = false;

    const api: NodeSettingsSyncApi = {
      getNodeSettings: vi.fn(async () => ({
        version: serverVersion,
        updatedAt: "2026-12-12T00:00:00Z",
        settings: serverSettings,
      })),
      updateNodeSettings: vi.fn(async (_nodeId, body) => {
        if (forceConflict || body.expectedVersion !== serverVersion) {
          throw new ApiError(409, "conflict", "version mismatch");
        }
        serverVersion += 1;
        serverSettings = body.settings;
        return {
          version: serverVersion,
          updatedAt: "2026-12-12T00:01:00Z",
          settings: serverSettings,
        };
      }),
    };

    const ok = await prefs.loadNodeSettings("node-local", api);
    expect(ok).toBe(true);
    expect(prefs.serverSyncVersion).toBe(2);
    expect(prefs.feedColumnWidth).toBe("wide");
    expect(prefs.notificationsEnabled).toBe(true);
    expect(prefs.permissionRules.codex?.allow).toEqual(["git status*"]);
    expect(prefs.permissionRules.codex?.deny).toEqual(["rm -rf*"]);
    expect(
      document.documentElement.style.getPropertyValue("--zavod-column-max"),
    ).toBe("58rem");

    // Mutate feed column width and add a rule -> triggers serialized PUTs.
    prefs.setFeedColumnWidth("full");
    expect(
      document.documentElement.style.getPropertyValue("--zavod-column-max"),
    ).toBe("100%");
    expect(prefs.addPermissionRule("codex", "allow", "npm test*")).toBe(true);
    // Duplicate rule returns false.
    expect(prefs.addPermissionRule("codex", "allow", "npm test*")).toBe(false);

    await vi.waitFor(() => {
      expect(prefs.serverSyncBusy).toBe(false);
      expect(prefs.serverSyncVersion).toBeGreaterThanOrEqual(3);
    });
    expect(serverSettings.feedColumnWidth).toBe("full");
    expect(serverSettings.permissionRules?.codex?.allow).toEqual([
      "git status*",
      "npm test*",
    ]);

    // Simulate external edit -> 409 conflict.
    forceConflict = true;
    prefs.removePermissionRule("codex", "deny", "rm -rf*");
    await vi.waitFor(() => {
      expect(prefs.serverSyncConflict).toBe(true);
    });
    expect(prefs.serverSyncError).toContain("другом браузере");

    // Reload resolves conflict cleanly.
    forceConflict = false;
    await prefs.reloadNodeSettings();
    expect(prefs.serverSyncConflict).toBe(false);
    expect(prefs.serverSyncError).toBeNull();
  });

  it("preserves user edits made while initial loadNodeSettings GET is in flight and persists them", async () => {
    const storage = createMemoryStorage();
    const prefs = new PreferencesStore({ storage });

    let resolveGet!: (v: Schemas["NodeSettingsResponse"]) => void;
    const savedBodies: Schemas["UpdateNodeSettingsRequest"][] = [];
    const api: NodeSettingsSyncApi = {
      getNodeSettings: vi.fn(
        () =>
          new Promise<Schemas["NodeSettingsResponse"]>((resolve) => {
            resolveGet = resolve;
          }),
      ),
      updateNodeSettings: vi.fn(async (_nodeId, body) => {
        savedBodies.push(body);
        return {
          version: body.expectedVersion + 1,
          updatedAt: "2026-12-12T00:05:00Z",
          settings: body.settings,
        };
      }),
    };

    const loadPromise = prefs.loadNodeSettings("node-local", api);
    // User edits width while initial GET is still pending.
    prefs.setFeedColumnWidth("wide");
    expect(prefs.feedColumnWidth).toBe("wide");

    resolveGet({
      version: 3,
      updatedAt: "2026-12-12T00:00:00Z",
      settings: {
        busySubmitMode: "queue",
        actionGroupDefault: "collapsed",
        readingFont: "mono",
        feedColumnWidth: "normal",
        notificationsEnabled: false,
        notificationsSound: false,
        harnessDefaultModes: {},
        permissionRules: {},
      },
    });
    await loadPromise;

    // Non-edited fields hydrate from server, while user's edited field wins and saves to v4.
    expect(prefs.readingFont).toBe("mono");
    expect(prefs.feedColumnWidth).toBe("wide");
    await vi.waitFor(() => {
      expect(savedBodies.length).toBe(1);
    });
    expect(savedBodies[0]!.expectedVersion).toBe(3);
    expect(savedBodies[0]!.settings.feedColumnWidth).toBe("wide");
    expect(prefs.serverSyncVersion).toBe(4);
  });

  it("LayoutStore columnWidth adapts across narrow/normal/wide/full and parseCleanPath strips stray quotes", () => {
    const layout = new LayoutStore({ viewportWidth: 1800, storage: null });
    layout.setFeedColumnWidth("narrow");
    const narrowW = layout.columnWidth;
    layout.setFeedColumnWidth("normal");
    const normalW = layout.columnWidth;
    layout.setFeedColumnWidth("wide");
    const wideW = layout.columnWidth;
    layout.setFeedColumnWidth("full");
    const fullW = layout.columnWidth;

    expect(narrowW).toBe(640);
    expect(normalW).toBe(832);
    expect(wideW).toBe(928);
    expect(fullW).toBeGreaterThan(wideW);

    expect(parseCleanPath('"internal/store/streams.go"').name).toBe("streams.go");
  });

  it("resolves multi-word FTS5 phraseJump query to matching snippet token and preserves targetTurnId", () => {
    const node = makeNode();
    const sess = makeSummary({ id: "sess-multi", title: "Sync work" });
    const res = buildSearchPaletteResults({
      query: "синхронизац WebSocket",
      nodeFilter: "all",
      nodes: [node],
      sessionsByNode: { "node-local": [sess] },
      wsConnected: true,
      nodeSummarySynced: { "node-local": true },
      recentSessionKeys: [],
      serverHits: [
        {
          nodeId: "node-local",
          sessionId: "sess-multi",
          title: "Sync work",
          harness: "codex",
          status: "idle",
          archived: false,
          seq: 22,
          turnId: "turn-sync-9",
          role: "assistant",
          snippet: "Проверили синхронизацию WebSocket и исправили гонку.",
          updatedAt: "2026-12-12T00:00:00Z",
        },
      ],
    });
    const item = res.items.find(
      (i): i is Extract<typeof i, { kind: "session" }> => i.kind === "session",
    );
    expect(item?.phraseJump?.targetTurnId).toBe("turn-sync-9");
    expect(item?.phraseJump?.query).toBe("синхронизац");
  });
});
