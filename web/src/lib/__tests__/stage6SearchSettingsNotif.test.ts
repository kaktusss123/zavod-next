import { mount, tick, unmount } from "svelte";
import { describe, expect, it, vi } from "vitest";
import type { NodeInfo, Schemas, SessionSummary, Stream, StreamEvent } from "../../gen/client.js";
import TurnCard from "../../components/feed/TurnCard.svelte";
import UserMessageBubble from "../../components/feed/UserMessageBubble.svelte";
import SettingsModal from "../../components/settings/SettingsModal.svelte";
import { ApiError } from "../api.js";
import { BackgroundNotificationTracker } from "../backgroundNotifications.js";
import { resolveChildRunSummary } from "../childVerdict.js";
import { buildSearchPaletteResults } from "../searchPalette.js";
import {
  PreferencesStore,
  type NodeSettingsSyncApi,
  type PreferencesStorage,
} from "../../stores/preferences.svelte.js";
import { LayoutStore } from "../../stores/layout.svelte.js";
import { parseCleanPath } from "../toolPresentation.js";
import { projectStreamTurns } from "../xray.js";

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
        isBackground: true,
        enabled: true,
        isSnoozed: () => false,
      }),
    ).toEqual([]);

    // Running -> waiting_input while hidden fires waiting_input.
    const running = makeSummary({ id: "s2", status: "running" });
    expect(
      tracker.evaluate([running], {
        isBackground: false,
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
        isBackground: true,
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
          isBackground: true,
          enabled: true,
          isSnoozed: () => false,
        },
      ),
    ).toEqual([]);

    // Transition to error while visible does NOT fire.
    expect(
      tracker.evaluate([makeSummary({ id: "s2", status: "error" })], {
        isBackground: false,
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
        isBackground: true,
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
        isBackground: true,
        enabled: true,
        isSnoozed: (_nodeId, sessionId) => sessionId === "s-snooze",
      },
    );
    expect(events).toEqual([]);
  });

  it("fires turn_completed on a new completed result turnId only when enabled", () => {
    const tracker = new BackgroundNotificationTracker();
    const hidden = { isBackground: true, enabled: true, isSnoozed: () => false };
    const allOn = { waitingInput: true, error: true, turnCompleted: true };
    const completed = (turnId: string) =>
      makeSummary({ id: "s1", status: "idle", result: { turnId, status: "completed", text: "done" } });

    // Initial load with an already completed turn never fires.
    expect(tracker.evaluate([completed("t1")], { ...hidden, events: allOn })).toEqual([]);
    // Same turnId again: no new completion.
    expect(tracker.evaluate([completed("t1")], { ...hidden, events: allOn })).toEqual([]);

    const fired = tracker.evaluate([completed("t2")], { ...hidden, events: allOn });
    expect(fired).toHaveLength(1);
    expect(fired[0]).toMatchObject({ kind: "turn_completed", sessionId: "s1" });

    // Default events (turnCompleted off) suppress the alert but advance the baseline.
    expect(tracker.evaluate([completed("t3")], hidden)).toEqual([]);
    expect(tracker.evaluate([completed("t3")], { ...hidden, events: allOn })).toEqual([]);

    // A failed turn is not a completion, and a focused visible tab never alerts.
    expect(
      tracker.evaluate(
        [makeSummary({ id: "s1", status: "idle", result: { turnId: "t4", status: "failed", text: "" } })],
        { ...hidden, events: allOn },
      ),
    ).toEqual([]);
    expect(
      tracker.evaluate([completed("t5")], { ...hidden, isBackground: false, events: allOn }),
    ).toEqual([]);
  });

  it("filters each event kind by notificationEvents and falls back to the next enabled kind", () => {
    const tracker = new BackgroundNotificationTracker();
    const hidden = { isBackground: true, enabled: true, isSnoozed: () => false };
    tracker.evaluate(
      [
        makeSummary({ id: "err", status: "running" }),
        makeSummary({ id: "wait", status: "running" }),
        makeSummary({ id: "done-wait", status: "running" }),
      ],
      hidden,
    );
    const events = tracker.evaluate(
      [
        makeSummary({ id: "err", status: "error" }),
        makeSummary({ id: "wait", status: "waiting_input" }),
        makeSummary({
          id: "done-wait",
          status: "waiting_input",
          result: { turnId: "t1", status: "completed", text: "" },
        }),
      ],
      { ...hidden, events: { waitingInput: false, error: false, turnCompleted: true } },
    );
    expect(events.map((e) => [e.sessionId, e.kind])).toEqual([["done-wait", "turn_completed"]]);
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
    // Browser-local preferences must NOT be clobbered by server NodeSettings snapshot.
    expect(prefs.feedColumnWidth).toBe("normal");
    expect(prefs.notificationsEnabled).toBe(false);
    // Node-scoped settings hydrate cleanly.
    expect(prefs.permissionRules.codex?.allow).toEqual(["git status*"]);
    expect(prefs.permissionRules.codex?.deny).toEqual(["rm -rf*"]);

    // Browser-local feedColumnWidth updates document CSS locally without touching server.
    prefs.setFeedColumnWidth("full");
    expect(
      document.documentElement.style.getPropertyValue("--zavod-column-max"),
    ).toBe("100%");
    // Adding a permission rule triggers serialized CAS PUT while preserving legacy server fields.
    expect(prefs.addPermissionRule("codex", "allow", "npm test*")).toBe(true);
    // Duplicate rule returns false.
    expect(prefs.addPermissionRule("codex", "allow", "npm test*")).toBe(false);

    await vi.waitFor(() => {
      expect(prefs.serverSyncBusy).toBe(false);
      expect(prefs.serverSyncVersion).toBeGreaterThanOrEqual(3);
    });
    expect(serverSettings.feedColumnWidth).toBe("wide");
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

  it("hydrates and preserves nodeColor, notificationEvents and newSessionDefaults across saves", async () => {
    const prefs = new PreferencesStore({ storage: createMemoryStorage() });
    let serverVersion = 1;
    let serverSettings: Schemas["NodeSettings"] = {
      nodeIcon: "rocket",
      nodeColor: "violet",
      notificationEvents: { waitingInput: false, error: true, turnCompleted: true },
      newSessionDefaults: { harness: "codex", modelId: "gpt-5.4", thinkingLevel: "high" },
    };
    const api: NodeSettingsSyncApi = {
      getNodeSettings: vi.fn(async () => ({ version: serverVersion, settings: serverSettings })),
      updateNodeSettings: vi.fn(async (_nodeId, body) => {
        serverVersion += 1;
        serverSettings = body.settings;
        return { version: serverVersion, settings: serverSettings };
      }),
    };

    expect(await prefs.loadNodeSettings("node-local", api)).toBe(true);
    expect(prefs.nodeIcon).toBe("rocket");
    expect(prefs.nodeColor).toBe("violet");
    // Browser-local notificationEvents stay browser-local (not overwritten by server snapshot).
    expect(prefs.notificationEvents).toEqual({
      waitingInput: true,
      error: true,
      turnCompleted: false,
      snoozeWoken: true,
    });
    expect(prefs.newSessionDefaults).toEqual({ harness: "codex", modelId: "gpt-5.4", thinkingLevel: "high" });

    // An unrelated node-scoped edit keeps both node fields and legacy server fields intact.
    prefs.setHarnessDefaultMode("codex", "read-only");
    await vi.waitFor(() => expect(serverVersion).toBe(2));
    expect(serverSettings).toMatchObject({
      nodeIcon: "rocket",
      nodeColor: "violet",
      notificationEvents: { waitingInput: false, error: true, turnCompleted: true },
      newSessionDefaults: { harness: "codex", modelId: "gpt-5.4", thinkingLevel: "high" },
    });

    expect(await prefs.setNodeIdentity({ color: "amber" })).toEqual({ ok: true });
    expect(serverSettings.nodeColor).toBe("amber");
    expect(serverSettings.nodeIcon).toBe("rocket");

    expect(await prefs.setNewSessionDefaults({ harness: " PI " })).toEqual({ ok: true });
    expect(serverSettings.newSessionDefaults).toEqual({ harness: "pi" });
    expect(await prefs.setNewSessionDefaults(null)).toEqual({ ok: true });
    expect(serverSettings.newSessionDefaults).toBeUndefined();

    // Updating browser-local notificationEvents persists to localStorage without touching server.
    prefs.setNotificationEvents({ waitingInput: false, turnCompleted: true, snoozeWoken: false });
    expect(prefs.notificationEvents).toEqual({
      waitingInput: false,
      error: true,
      turnCompleted: true,
      snoozeWoken: false,
    });
  });

  it("preserves user node-scoped edits made while initial loadNodeSettings GET is in flight and persists them", async () => {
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
    // User edits codex default mode while initial GET is still pending.
    prefs.setHarnessDefaultMode("codex", "read-only");
    expect(prefs.harnessDefaultModes.codex).toBe("read-only");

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
        harnessDefaultModes: { agy: "auto" },
        permissionRules: {},
      },
    });
    await loadPromise;

    // Non-edited node fields hydrate from server, while user's edited mode wins and saves to v4.
    expect(prefs.harnessDefaultModes.agy).toBe("auto");
    expect(prefs.harnessDefaultModes.codex).toBe("read-only");
    // Browser-local fields remain untouched by server snapshot.
    expect(prefs.readingFont).toBe("system");
    await vi.waitFor(() => {
      expect(savedBodies.length).toBe(1);
    });
    expect(savedBodies[0]!.expectedVersion).toBe(3);
    expect(savedBodies[0]!.settings.harnessDefaultModes).toEqual({
      agy: "auto",
      codex: "read-only",
    });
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

    // Unlisted session branch must also resolve multi-word query and preserve targetTurnId/targetSeq.
    const unlisted = buildSearchPaletteResults({
      query: "синхронизац WebSocket",
      nodeFilter: "all",
      nodes: [node],
      sessionsByNode: { "node-local": [] },
      wsConnected: true,
      nodeSummarySynced: { "node-local": true },
      recentSessionKeys: [],
      serverHits: [
        {
          nodeId: "node-local",
          sessionId: "sess-unlisted",
          title: "Older session",
          harness: "agy",
          status: "idle",
          archived: true,
          seq: 44,
          turnId: "turn-unlisted-4",
          role: "assistant",
          snippet: "Починили синхронизацию WebSocket на узле.",
          updatedAt: "2026-12-12T00:00:00Z",
        },
      ],
    });
    const unlistedItem = unlisted.items.find(
      (i): i is Extract<typeof i, { kind: "session" }> => i.kind === "session",
    );
    expect(unlistedItem?.phraseJump?.targetTurnId).toBe("turn-unlisted-4");
    expect(unlistedItem?.phraseJump?.targetSeq).toBe(44);
    expect(unlistedItem?.phraseJump?.query).toBe("синхронизац");
  });

  it("replays incremental permission rule edits over server rules during GET and isolates epoch-2 saves from slow epoch-1 PUTs", async () => {
    const storage = createMemoryStorage();
    const prefs = new PreferencesStore({ storage });

    let resolveGet1!: (v: Schemas["NodeSettingsResponse"]) => void;
    let resolvePut1!: (v: Schemas["NodeSettingsResponse"]) => void;
    let putCount = 0;
    const savedBodies: Schemas["UpdateNodeSettingsRequest"][] = [];

    const api: NodeSettingsSyncApi = {
      getNodeSettings: vi
        .fn()
        .mockImplementationOnce(
          () =>
            new Promise<Schemas["NodeSettingsResponse"]>((resolve) => {
              resolveGet1 = resolve;
            }),
        )
        .mockImplementationOnce(async () => ({
          version: 10,
          updatedAt: "2026-12-12T01:00:00Z",
          settings: {
            busySubmitMode: "steer",
            actionGroupDefault: "collapsed",
            readingFont: "system",
            feedColumnWidth: "normal",
            notificationsEnabled: false,
            notificationsSound: false,
            harnessDefaultModes: {},
            permissionRules: {
              agy: { allow: [], deny: ["rm -rf*"] },
            },
          },
        })),
      updateNodeSettings: vi.fn(async (_nodeId, body) => {
        putCount += 1;
        savedBodies.push(body);
        if (putCount === 1) {
          return new Promise<Schemas["NodeSettingsResponse"]>((resolve) => {
            resolvePut1 = resolve;
          });
        }
        return {
          version: body.expectedVersion + 1,
          updatedAt: "2026-12-12T01:05:00Z",
          settings: body.settings,
        };
      }),
    };

    const load1 = prefs.loadNodeSettings("node-local", api);
    // Add a codex allow rule while initial GET is still in flight.
    prefs.addPermissionRule("codex", "allow", "git status*");

    resolveGet1({
      version: 5,
      updatedAt: "2026-12-12T00:50:00Z",
      settings: {
        busySubmitMode: "steer",
        actionGroupDefault: "collapsed",
        readingFont: "system",
        feedColumnWidth: "normal",
        notificationsEnabled: false,
        notificationsSound: false,
        harnessDefaultModes: {},
        permissionRules: {
          agy: { allow: [], deny: ["rm -rf*"] },
        },
      },
    });
    await load1;

    // Server agy deny rule MUST be preserved alongside the newly added codex allow rule.
    expect(prefs.permissionRules.agy?.deny).toEqual(["rm -rf*"]);
    expect(prefs.permissionRules.codex?.allow).toEqual(["git status*"]);

    // Epoch-1 PUT is currently in flight (unresolved). Reload into epoch 2.
    await prefs.reloadNodeSettings();
    expect(prefs.serverSyncVersion).toBe(10);
    expect(prefs.serverSyncBusy).toBe(false);

    // Edit in epoch 2 MUST trigger PUT #2 immediately without being blocked by slow epoch-1 PUT.
    prefs.setHarnessDefaultMode("codex", "read-only");
    await vi.waitFor(() => {
      expect(putCount).toBe(2);
      expect(prefs.serverSyncVersion).toBe(11);
      expect(prefs.serverSyncBusy).toBe(false);
    });
    expect(savedBodies[1]!.expectedVersion).toBe(10);
    expect(savedBodies[1]!.settings.harnessDefaultModes?.codex).toBe("read-only");

    // Late epoch-1 PUT settles now -> must NOT corrupt version or busy state.
    resolvePut1({
      version: 6,
      updatedAt: "2026-12-12T00:55:00Z",
      settings: savedBodies[0]!.settings,
    });
    await Promise.resolve();
    expect(prefs.serverSyncVersion).toBe(11);
    expect(prefs.serverSyncBusy).toBe(false);
  });

  it("SettingsModal never leaks or mutates local permission rules when targeting a remote node whose GET failed", async () => {
    const storage = createMemoryStorage();
    const prefs = new PreferencesStore({ storage });
    prefs.addPermissionRule("codex", "allow", "local-only-rule*");
    prefs.serverSyncNodeId = "node-local";

    const remoteNode = makeNode({
      nodeId: "node-remote",
      name: "Remote Linux",
      role: "node",
      state: "online",
      supportsNodeSettings: true,
    });

    const host = document.createElement("div");
    document.body.appendChild(host);
    const onLoadNodeSettings = vi.fn(async () => {
      throw new Error("remote timeout");
    });
    const onSaveNodeSettings = vi.fn();

    const comp = mount(SettingsModal, {
      target: host,
      props: {
        open: true,
        preferences: prefs,
        initialSectionId: "session",
        activeNode: remoteNode,
        nodes: [makeNode(), remoteNode],
        onLoadNodeSettings,
        onSaveNodeSettings,
        onClose: vi.fn(),
      },
    });

    try {
      await vi.waitFor(() => {
        expect(onLoadNodeSettings).toHaveBeenCalledWith("node-remote");
      });
      await tick();

      // Expand codex row to inspect its rules editor on the failed remote node.
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-harness-toggle-codex"]')!
        .click();
      await tick();

      // Local rule must NEVER be rendered for remote target.
      expect(document.body.textContent).not.toContain("local-only-rule*");

      const input = document.querySelector<HTMLInputElement>(
        '[data-testid="settings-permission-rule-input"]',
      )!;
      const addBtn = document.querySelector<HTMLButtonElement>(
        '[data-testid="settings-permission-rule-add-btn"]',
      )!;
      expect(input.disabled).toBe(true);
      expect(addBtn.disabled).toBe(true);
      expect(onSaveNodeSettings).not.toHaveBeenCalled();
      expect(prefs.permissionRules.codex?.allow).toEqual(["local-only-rule*"]);
    } finally {
      unmount(comp);
      host.remove();
    }
  });

  it("reveals token counts with work details, shows Отправка… on dashed bubble, and cleans active subagent captions", async () => {
    const events: StreamEvent[] = [
      {
        seq: 1,
        sessionId: "sess-c",
        streamId: "sess-c:root",
        turnId: "t1",
        createdAt: "2026-12-12T00:00:00Z",
        payload: { kind: "message", role: "user", text: "Do big task" },
      },
      {
        seq: 2,
        sessionId: "sess-c",
        streamId: "sess-c:root",
        turnId: "t1",
        createdAt: "2026-12-12T00:00:01Z",
        payload: {
          kind: "tool_call",
          toolCallId: "tc-1",
          name: "read_file",
          category: "read",
          status: "completed",
          summary: '"internal/store/streams.go"',
        },
      },
      {
        seq: 3,
        sessionId: "sess-c",
        streamId: "sess-c:root",
        turnId: "t1",
        createdAt: "2026-12-12T00:00:02Z",
        payload: {
          kind: "compaction",
          tokensBefore: 140000,
          tokensAfter: 32000,
        },
      },
      {
        seq: 4,
        sessionId: "sess-c",
        streamId: "sess-c:root",
        turnId: "t1",
        createdAt: "2026-12-12T00:00:03Z",
        payload: { kind: "message", role: "assistant", text: "Final answer." },
      },
      {
        seq: 5,
        sessionId: "sess-c",
        streamId: "sess-c:root",
        turnId: "t1",
        createdAt: "2026-12-12T00:00:04Z",
        payload: { kind: "turn", status: "completed" },
      },
    ];

    const turns = projectStreamTurns(events, "sess-c:root");
    expect(turns).toHaveLength(1);

    const host = document.createElement("div");
    document.body.appendChild(host);
    const turnComp = mount(TurnCard, {
      target: host,
      props: {
        turn: turns[0]!,
        streams: [],
        allEvents: events,
        isActiveTurn: false,
      },
    });
    const bubbleHost = document.createElement("div");
    document.body.appendChild(bubbleHost);
    const bubbleComp = mount(UserMessageBubble, {
      target: bubbleHost,
      props: {
        segmentId: "opt-1",
        message: {
          id: "opt-1",
          seq: 0,
          role: "user",
          text: "Уточнение в полёте",
          createdAt: "",
          attachments: [],
          deliveryState: "dispatching",
          inputMode: "steer",
          streaming: false,
        },
      },
    });

    try {
      await tick();
      const foldBtn = host.querySelector<HTMLButtonElement>('[data-testid="turn-summary-fold"]');
      expect(foldBtn?.getAttribute("aria-expanded")).toBe("false");
      expect(host.querySelector('[data-testid="compaction-divider"]')).toBeNull();
      foldBtn!.click();
      await tick();
      const divider = host.querySelector('[data-testid="compaction-divider"]');
      expect(divider).not.toBeNull();
      expect(divider?.textContent).toContain("Контекст сжат");
      expect(divider?.textContent).toContain("140\u00a0000 → 32\u00a0000");

      // Dashed waiting bubble displays quiet "Отправка…" label underneath.
      expect(
        bubbleHost.querySelector('[data-testid="user-bubble-sending-label"]')?.textContent?.trim(),
      ).toBe("Отправка…");

      // Active subagent caption cleans quotes via formatActiveActionCaption.
      const subStream: Stream = {
        id: "sess-c:sub-1",
        sessionId: "sess-c",
        role: "subagent",
        parentStreamId: "sess-c:root",
        title: "Worker",
        harness: "agy",
        status: "running",
        startedAt: "2026-12-12T00:00:00Z",
      };
      const subEvents: StreamEvent[] = [
        {
          seq: 1,
          sessionId: "sess-c",
          streamId: subStream.id,
          turnId: "st1",
          createdAt: "2026-12-12T00:00:00Z",
          payload: { kind: "turn", status: "started" },
        },
        {
          seq: 2,
          sessionId: "sess-c",
          streamId: subStream.id,
          turnId: "st1",
          createdAt: "2026-12-12T00:00:01Z",
          payload: {
            kind: "tool_call",
            toolCallId: "tc-sub-1",
            name: "read_file",
            category: "read",
            status: "running",
            summary: '"internal/store/streams.go"',
          },
        },
      ];
      const summary = resolveChildRunSummary(subStream, subEvents, [subStream], {
        isStale: false,
      });
      expect(summary.activeActionLabel).toBe("Читаю streams.go");

      // Reversed Codex compaction (bare event followed by stats event) merges into one divider keeping token stats.
      const mergedTurns = projectStreamTurns(
        [
          {
            seq: 1,
            sessionId: "sess-m",
            streamId: "sess-m:root",
            turnId: "tm1",
            createdAt: "2026-12-12T00:00:00Z",
            payload: { kind: "compaction" },
          },
          {
            seq: 2,
            sessionId: "sess-m",
            streamId: "sess-m:root",
            turnId: "tm1",
            createdAt: "2026-12-12T00:00:01Z",
            payload: { kind: "compaction", tokensBefore: 150000, tokensAfter: 30000 },
          },
        ],
        "sess-m:root",
      );
      expect(mergedTurns[0]?.segments).toHaveLength(1);
      const mergedSeg = mergedTurns[0]?.segments[0];
      expect(mergedSeg?.kind === "compaction" ? mergedSeg.tokensBefore : null).toBe(150000);
      expect(mergedSeg?.kind === "compaction" ? mergedSeg.tokensAfter : null).toBe(30000);
    } finally {
      unmount(turnComp);
      unmount(bubbleComp);
      host.remove();
      bubbleHost.remove();
    }
  });

  it("isolates remote rules before serverSyncNodeId loads, isolates node switches/v0 nodes, merges per-harness modes, and coalesces background alerts", async () => {
    // 1. Remote node before serverSyncNodeId is known must never expose local rules or skip remote GET.
    const storage = createMemoryStorage();
    const prefs = new PreferencesStore({ storage });
    prefs.addPermissionRule("codex", "allow", "local-startup-rule*");
    expect(prefs.serverSyncNodeId).toBeNull();

    const remoteNode = makeNode({
      nodeId: "node-remote-startup",
      name: "Remote Startup",
      role: "node",
      state: "online",
      supportsNodeSettings: true,
    });
    const onLoadRemote = vi.fn(async () => ({
      version: 1,
      updatedAt: "2026-12-12T00:00:00Z",
      settings: {
        busySubmitMode: "steer" as const,
        actionGroupDefault: "collapsed" as const,
        readingFont: "system" as const,
        feedColumnWidth: "normal" as const,
        notificationsEnabled: false,
        notificationsSound: false,
        harnessDefaultModes: {},
        permissionRules: { codex: { allow: ["remote-only*"], deny: [] } },
      },
    }));
    const host = document.createElement("div");
    document.body.appendChild(host);
    const modal = mount(SettingsModal, {
      target: host,
      props: {
        open: true,
        preferences: prefs,
        initialSectionId: "session",
        activeNode: remoteNode,
        nodes: [remoteNode],
        onLoadNodeSettings: onLoadRemote,
        onSaveNodeSettings: vi.fn(),
        onClose: vi.fn(),
      },
    });
    try {
      await vi.waitFor(() => {
        expect(onLoadRemote).toHaveBeenCalledWith("node-remote-startup");
      });
      await tick();
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-harness-toggle-codex"]')!
        .click();
      await tick();
      expect(document.body.textContent).not.toContain("local-startup-rule*");
      expect(document.body.textContent).toContain("remote-only*");
    } finally {
      unmount(modal);
      host.remove();
    }

    // 2. Switching to a fresh v0 node or failed GET must never leak old node rules.
    const putCalls: Array<{ nodeId: string; body: Schemas["UpdateNodeSettingsRequest"] }> = [];
    const api: NodeSettingsSyncApi = {
      getNodeSettings: vi.fn(async (nodeId: string): Promise<Schemas["NodeSettingsResponse"]> => {
        if (nodeId === "node-a") {
          return {
            version: 2,
            updatedAt: "2026-12-12T00:00:00Z",
            settings: {
              busySubmitMode: "steer",
              actionGroupDefault: "collapsed",
              readingFont: "system",
              feedColumnWidth: "normal",
              notificationsEnabled: false,
              notificationsSound: false,
              harnessDefaultModes: { codex: "auto" },
              permissionRules: { codex: { allow: ["node-a-rule*"], deny: [] } },
            },
          };
        }
        if (nodeId === "node-fail") {
          throw new Error("boom");
        }
        return {
          version: 0,
          updatedAt: "2026-12-12T00:00:00Z",
          settings: {
            busySubmitMode: "steer",
            actionGroupDefault: "collapsed",
            readingFont: "system",
            feedColumnWidth: "normal",
            notificationsEnabled: false,
            notificationsSound: false,
            harnessDefaultModes: {},
            permissionRules: {},
          },
        };
      }),
      updateNodeSettings: vi.fn(async (nodeId, body) => {
        putCalls.push({ nodeId, body });
        return {
          version: body.expectedVersion + 1,
          updatedAt: "2026-12-12T00:01:00Z",
          settings: body.settings,
        };
      }),
    };

    const p2 = new PreferencesStore({ storage: createMemoryStorage() });
    await p2.loadNodeSettings("node-a", api);
    expect(p2.permissionRules.codex?.allow).toEqual(["node-a-rule*"]);

    // Failed GET on node-fail must clear serverSyncLoaded so node edit does NOT PUT to node-fail.
    expect(await p2.loadNodeSettings("node-fail", api)).toBe(false);
    p2.setHarnessDefaultMode("codex", "read-only");
    await Promise.resolve();
    expect(putCalls).toHaveLength(0);

    // Loading fresh v0 node-b must clear node-a rules before PUT.
    expect(await p2.loadNodeSettings("node-b", api)).toBe(true);
    expect(p2.permissionRules).toEqual({});
    p2.setHarnessDefaultMode("codex", "workspace-write");
    await vi.waitFor(() => {
      expect(putCalls).toHaveLength(1);
    });
    expect(putCalls[0]!.nodeId).toBe("node-b");
    expect(putCalls[0]!.body.settings.permissionRules).toEqual({});

    // 3. Per-harness mode edit during GET & rule edit during reloadNodeSettings are preserved.
    let resolveReload!: (v: Schemas["NodeSettingsResponse"]) => void;
    const reloadPuts: Schemas["UpdateNodeSettingsRequest"][] = [];
    const reloadApi: NodeSettingsSyncApi = {
      getNodeSettings: vi.fn(
        () =>
          new Promise<Schemas["NodeSettingsResponse"]>((resolve) => {
            resolveReload = resolve;
          }),
      ),
      updateNodeSettings: vi.fn(async (_n, body) => {
        reloadPuts.push(body);
        return { version: body.expectedVersion + 1, updatedAt: "2026-12-12T00:02:00Z", settings: body.settings };
      }),
    };
    const p3 = new PreferencesStore({ storage: createMemoryStorage() });
    const loadP3 = p3.loadNodeSettings("node-c", reloadApi, { forceOverwrite: true });
    p3.setHarnessDefaultMode("pi", "plan");
    p3.addPermissionRule("pi", "allow", "ls*");
    resolveReload({
      version: 4,
      updatedAt: "2026-12-12T00:01:00Z",
      settings: {
        busySubmitMode: "steer",
        actionGroupDefault: "collapsed",
        readingFont: "system",
        feedColumnWidth: "normal",
        notificationsEnabled: false,
        notificationsSound: false,
        harnessDefaultModes: { codex: "auto" },
        permissionRules: { agy: { allow: [], deny: ["rm -rf*"] } },
      },
    });
    await loadP3;
    expect(p3.harnessDefaultModes).toEqual({ codex: "auto", pi: "plan" });
    expect(p3.permissionRules.agy?.deny).toEqual(["rm -rf*"]);
    expect(p3.permissionRules.pi?.allow).toEqual(["ls*"]);
    await vi.waitFor(() => {
      expect(reloadPuts).toHaveLength(1);
    });

    // 4. BackgroundNotificationTracker coalesces running/0 -> running/1 -> waiting_input/1 into one alert.
    const tracker = new BackgroundNotificationTracker();
    const opts = { enabled: true, isBackground: true, isSnoozed: () => false };
    expect(tracker.evaluate([makeSummary({ status: "running", pendingDialogsCount: 0 })], opts)).toHaveLength(0);
    expect(tracker.evaluate([makeSummary({ status: "running", pendingDialogsCount: 1 })], opts)).toHaveLength(1);
    expect(tracker.evaluate([makeSummary({ status: "waiting_input", pendingDialogsCount: 1 })], opts)).toHaveLength(0);
  });
});
