import { beforeEach, describe, expect, it, vi } from "vitest";
import type { SessionSummary } from "../../gen/client.js";
import type { ZavodApi } from "../../lib/api.js";
import { computeTextFingerprint } from "../../lib/feedReadingAnchor.js";
import { SessionNavigationController } from "../../lib/sessionNavigation.js";
import { formatSessionHash } from "../../lib/sessionRoute.js";
import { createAppStores } from "../app.svelte.js";
import {
  ReadingStateStore,
  type ReadingSnapshot,
} from "../readingState.svelte.js";

function makeSnapshot(overrides: Partial<ReadingSnapshot> = {}): ReadingSnapshot {
  return {
    followBottom: false,
    anchor: {
      turnId: "turn-8",
      segmentId: "msg-16",
      blockIndex: 2,
      blockTag: "P",
      blockFingerprint: computeTextFingerprint("Paragraph with anchor38"),
      offsetPx: 328,
      withinBlockRatio: 0,
    },
    selection: null,
    focus: null,
    nodeEpoch: "epoch-1",
    capturedAt: 1000,
    ...overrides,
  };
}

describe("ReadingStateStore", () => {
  it("isolates snapshots and disclosures by (nodeId, sessionId, streamId) and never touches Web Storage", () => {
    const localSetSpy = vi.spyOn(Storage.prototype, "setItem");
    const store = new ReadingStateStore();

    const addrA = { nodeId: "node-a", sessionId: "shared-id", streamId: "stream-root" };
    const addrB = { nodeId: "node-b", sessionId: "shared-id", streamId: "stream-root" };
    const addrSub = { nodeId: "node-a", sessionId: "shared-id", streamId: "stream-sub-1" };

    store.saveSnapshot(addrA, makeSnapshot({ nodeEpoch: "epoch-a" }));
    store.saveSnapshot(
      addrB,
      makeSnapshot({
        followBottom: true,
        anchor: null,
        focus: { kind: "feed" },
        nodeEpoch: "epoch-b",
      }),
    );
    store.saveSnapshot(addrSub, makeSnapshot({ nodeEpoch: "epoch-a" }));

    store.toggleGroup(addrA, "grp-1");
    store.toggleTool(addrA, "tool-1", "more");
    store.toggleTool(addrA, "tool-1", "technical");
    store.toggleTool(addrA, "tool-1", "subagent");

    expect(store.getSnapshot(addrA)?.nodeEpoch).toBe("epoch-a");
    expect(store.getSnapshot(addrB)?.followBottom).toBe(true);
    expect(store.isGroupExpanded(addrA, "grp-1")).toBe(true);
    expect(store.isGroupExpanded(addrB, "grp-1")).toBe(false);
    expect(store.isToolExpanded(addrA, "tool-1", "more")).toBe(true);
    expect(store.isToolExpanded(addrA, "tool-1", "technical")).toBe(true);
    expect(store.isToolExpanded(addrA, "tool-1", "subagent")).toBe(true);
    expect(store.isToolExpanded(addrB, "tool-1", "more")).toBe(false);

    // Clearing node-a's session removes both root and subagent streams without touching node-b
    store.clearSession("node-a", "shared-id");
    expect(store.getSnapshot(addrA)).toBeUndefined();
    expect(store.getSnapshot(addrSub)).toBeUndefined();
    expect(store.isGroupExpanded(addrA, "grp-1")).toBe(false);
    expect(store.getSnapshot(addrB)?.nodeEpoch).toBe("epoch-b");

    expect(localSetSpy).not.toHaveBeenCalled();
  });

  it("retains more than 300 stream snapshots in tab memory without silent eviction and clears on confirmed session loss", () => {
    const store = new ReadingStateStore();

    for (let i = 1; i <= 320; i += 1) {
      store.saveSnapshot(
        { nodeId: "node-a", sessionId: `sess-${i}`, streamId: "stream-root" },
        makeSnapshot({ capturedAt: i }),
      );
    }

    expect(
      store.getSnapshot({
        nodeId: "node-a",
        sessionId: "sess-1",
        streamId: "stream-root",
      })?.capturedAt,
    ).toBe(1);
    expect(
      store.getSnapshot({
        nodeId: "node-a",
        sessionId: "sess-201",
        streamId: "stream-root",
      })?.capturedAt,
    ).toBe(201);
    expect(
      store.getSnapshot({
        nodeId: "node-a",
        sessionId: "sess-320",
        streamId: "stream-root",
      })?.capturedAt,
    ).toBe(320);

    store.clearSession("node-a", "sess-1");
    expect(
      store.getSnapshot({
        nodeId: "node-a",
        sessionId: "sess-1",
        streamId: "stream-root",
      }),
    ).toBeUndefined();
    expect(
      store.getSnapshot({
        nodeId: "node-a",
        sessionId: "sess-320",
        streamId: "stream-root",
      })?.capturedAt,
    ).toBe(320);
  });

  it("does not retain default follow-bottom snapshots without anchor, selection, or focus across many addresses and revisits", () => {
    const store = new ReadingStateStore();

    for (let i = 1; i <= 150; i += 1) {
      store.saveSnapshot(
        { nodeId: "node-a", sessionId: `sess-${i}`, streamId: "stream-root" },
        makeSnapshot({
          followBottom: true,
          anchor: null,
          selection: null,
          focus: null,
          capturedAt: i,
        }),
      );
    }
    expect(store.snapshotCount).toBe(0);

    // Returning to bottom edge after an earlier scrolled-up visit removes the old snapshot
    // while leaving explicit X-Ray disclosures intact.
    const addr = { nodeId: "node-a", sessionId: "sess-1", streamId: "stream-root" };
    store.saveSnapshot(addr, makeSnapshot());
    store.toggleGroup(addr, "grp-1");
    expect(store.snapshotCount).toBe(1);

    store.saveSnapshot(
      addr,
      makeSnapshot({
        followBottom: true,
        anchor: null,
        selection: null,
        focus: null,
      }),
    );
    expect(store.getSnapshot(addr)).toBeUndefined();
    expect(store.snapshotCount).toBe(0);
    expect(store.isGroupExpanded(addr, "grp-1")).toBe(true);
  });

  it("clears multiple sessions in one batch and blocks recapture after proven removal", () => {
    const store = new ReadingStateStore();
    const addr1 = { nodeId: "node-a", sessionId: "sess-1", streamId: "stream-root" };
    const addr2 = { nodeId: "node-a", sessionId: "sess-2", streamId: "stream-root" };
    const addrKeep = { nodeId: "node-a", sessionId: "sess-3", streamId: "stream-root" };
    const addrOtherNode = { nodeId: "node-b", sessionId: "sess-1", streamId: "stream-root" };

    for (const addr of [addr1, addr2, addrKeep, addrOtherNode]) {
      store.saveSnapshot(addr, makeSnapshot());
      store.toggleGroup(addr, "grp-1");
    }

    const captureRemoved = vi.fn(() => {
      store.saveSnapshot(addr1, makeSnapshot({ capturedAt: 9999 }));
    });
    const captureKept = vi.fn();
    store.registerCapture(captureRemoved, { nodeId: "node-a", sessionId: "sess-1" });
    store.registerCapture(captureKept, { nodeId: "node-a", sessionId: "sess-3" });

    store.clearSessions("node-a", ["sess-1", "sess-2"]);

    expect(store.getSnapshot(addr1)).toBeUndefined();
    expect(store.getSnapshot(addr2)).toBeUndefined();
    expect(store.isGroupExpanded(addr1, "grp-1")).toBe(false);
    expect(store.isGroupExpanded(addr2, "grp-1")).toBe(false);
    expect(store.getSnapshot(addrKeep)).toBeDefined();
    expect(store.isGroupExpanded(addrKeep, "grp-1")).toBe(true);
    expect(store.getSnapshot(addrOtherNode)).toBeDefined();
    expect(store.isGroupExpanded(addrOtherNode, "grp-1")).toBe(true);

    store.captureActive();
    expect(captureRemoved).not.toHaveBeenCalled();
    expect(captureKept).toHaveBeenCalledTimes(1);
    expect(store.getSnapshot(addr1)).toBeUndefined();
  });

  it("preserves live registration and saved state across delayed first shell.snapshot and clears only proven deletions", async () => {
    const makeSummary = (nodeId: string, id: string): SessionSummary => ({
      id,
      nodeId,
      title: `Task ${id}`,
      harness: "codex",
      status: "idle",
      queuePaused: false,
      hasUncertain: false,
      pendingDialogsCount: 0,
      queuedCount: 0,
      createdAt: "2026-12-06T00:00:00Z",
      updatedAt: "2026-12-06T00:00:00Z",
    });

    const listNodes = vi.fn<ZavodApi["listNodes"]>().mockResolvedValue({
      localNodeId: "node-local",
      nodes: [],
    });
    const app = createAppStores({
      api: { listNodes } as unknown as ZavodApi,
    });
    const { shell, readingState } = app;

    try {
      const liveAddr = { nodeId: "node-a", sessionId: "sess-live", streamId: "stream-root" };
      const savedAddr = { nodeId: "node-a", sessionId: "sess-saved", streamId: "stream-root" };
      const knownAddr = { nodeId: "node-a", sessionId: "sess-known", streamId: "stream-root" };

      // User opened sess-live via direct link before the first shell.snapshot arrived,
      // and already navigated away from sess-saved before that delayed snapshot arrived.
      const captureLive = vi.fn(() => {
        readingState.saveSnapshot(liveAddr, makeSnapshot({ capturedAt: 2000 }));
      });
      readingState.registerCapture(captureLive, {
        nodeId: "node-a",
        sessionId: "sess-live",
      });
      readingState.toggleGroup(liveAddr, "grp-live");
      readingState.saveSnapshot(savedAddr, makeSnapshot({ capturedAt: 1500 }));
      readingState.toggleGroup(savedAddr, "grp-saved");

      // Delayed first shell.snapshot (seq=1) does not include sess-live or sess-saved yet.
      shell.handleFrame({
        type: "shell.snapshot",
        nodeId: "node-a",
        nodeEpoch: "epoch-1",
        seq: 1,
        items: [makeSummary("node-a", "sess-known")],
      });

      // Neither live capture registration nor saved reading state/disclosures are dropped.
      expect(readingState.isGroupExpanded(liveAddr, "grp-live")).toBe(true);
      expect(readingState.getSnapshot(savedAddr)?.capturedAt).toBe(1500);
      expect(readingState.isGroupExpanded(savedAddr, "grp-saved")).toBe(true);

      // Subsequent delta brings sess-live and sess-saved into the confirmed list.
      shell.handleFrame({
        type: "shell.delta",
        nodeId: "node-a",
        nodeEpoch: "epoch-1",
        seq: 2,
        upserts: [
          makeSummary("node-a", "sess-live"),
          makeSummary("node-a", "sess-saved"),
        ],
        removedIds: [],
      });

      // Leaving sess-live still captures because its registration survived the delayed snapshot.
      readingState.captureActive();
      expect(captureLive).toHaveBeenCalledTimes(1);
      expect(readingState.getSnapshot(liveAddr)?.capturedAt).toBe(2000);

      // Save state for previously known sess-known as well.
      readingState.saveSnapshot(knownAddr, makeSnapshot({ capturedAt: 1000 }));
      readingState.toggleGroup(knownAddr, "grp-known");

      // Stale snapshot with smaller seq in same epoch is ignored and does not clear anything.
      shell.handleFrame({
        type: "shell.snapshot",
        nodeId: "node-a",
        nodeEpoch: "epoch-1",
        seq: 1,
        items: [],
      });
      expect(readingState.getSnapshot(knownAddr)?.capturedAt).toBe(1000);

      // Delta with both removedIds and upsert for the same ID lets upsert win.
      shell.handleFrame({
        type: "shell.delta",
        nodeId: "node-a",
        nodeEpoch: "epoch-1",
        seq: 3,
        upserts: [makeSummary("node-a", "sess-live")],
        removedIds: ["sess-live"],
      });
      expect(readingState.getSnapshot(liveAddr)?.capturedAt).toBe(2000);

      // Next confirmed snapshot drops previously known sess-known -> proven deletion clears it.
      shell.handleFrame({
        type: "shell.snapshot",
        nodeId: "node-a",
        nodeEpoch: "epoch-1",
        seq: 4,
        items: [
          makeSummary("node-a", "sess-live"),
          makeSummary("node-a", "sess-saved"),
        ],
      });
      expect(readingState.getSnapshot(knownAddr)).toBeUndefined();
      expect(readingState.isGroupExpanded(knownAddr, "grp-known")).toBe(false);
      expect(readingState.getSnapshot(liveAddr)?.capturedAt).toBe(2000);

      // Delta removes sess-live -> clears snapshot, disclosures, and capture registration.
      shell.handleFrame({
        type: "shell.delta",
        nodeId: "node-a",
        nodeEpoch: "epoch-1",
        seq: 5,
        upserts: [],
        removedIds: ["sess-live"],
      });
      expect(readingState.getSnapshot(liveAddr)).toBeUndefined();
      expect(readingState.isGroupExpanded(liveAddr, "grp-live")).toBe(false);
      captureLive.mockClear();
      readingState.captureActive();
      expect(captureLive).not.toHaveBeenCalled();

      // If catalog forgets node-a, the next first snapshot after rediscovery preserves
      // uncertain state for sess-saved until deletion is actually proven.
      await shell.loadNodes();
      shell.handleFrame({
        type: "shell.snapshot",
        nodeId: "node-a",
        nodeEpoch: "epoch-2",
        seq: 1,
        items: [],
      });
      expect(readingState.getSnapshot(savedAddr)?.capturedAt).toBe(1500);
    } finally {
      app.destroy();
    }
  });
});

describe("SessionNavigationController", () => {
  beforeEach(() => {
    window.history.replaceState(null, "", "/");
  });

  it("pushes one history entry for deliberate transitions and never duplicates on initial sync, technical updates, or back/forward", () => {
    const app = createAppStores();
    const { session, readingState } = app;
    vi.spyOn(app.ws, "send").mockReturnValue(true);
    const capturedSessions: Array<string | null> = [];
    readingState.registerCapture(() => {
      capturedSessions.push(
        session.activeNodeId && session.activeSessionId
          ? `${session.activeNodeId}:${session.activeSessionId}`
          : null,
      );
    });

    const pushSpy = vi.spyOn(window.history, "pushState");
    const replaceSpy = vi.spyOn(window.history, "replaceState");

    // Direct initial hash opens the session without pushing a duplicate entry
    window.history.replaceState(null, "", formatSessionHash("node-1", "sess-1"));
    replaceSpy.mockClear();

    const nav = new SessionNavigationController(session, readingState);
    const unmount = nav.mount();
    try {
      expect(session.activeNodeId).toBe("node-1");
      expect(session.activeSessionId).toBe("sess-1");
      expect(pushSpy).toHaveBeenCalledTimes(0);
      expect(replaceSpy).toHaveBeenCalledTimes(0);

      // Deliberate card selection pushes exactly 1 history entry and captures outgoing reading state first
      nav.selectSession("node-2", "sess-1");
      expect(capturedSessions).toEqual(["node-1:sess-1"]);
      expect(pushSpy).toHaveBeenCalledTimes(1);
      expect(window.location.hash).toBe("#/nodes/node-2/sessions/sess-1");
      expect(session.activeNodeId).toBe("node-2");
      expect(session.activeSessionId).toBe("sess-1");

      // Selecting the already-active session does not push a duplicate
      nav.selectSession("node-2", "sess-1");
      expect(pushSpy).toHaveBeenCalledTimes(1);

      // Deliberate transition to empty form pushes 1 entry
      nav.navigateToEmpty();
      expect(capturedSessions).toEqual(["node-1:sess-1", "node-2:sess-1"]);
      expect(pushSpy).toHaveBeenCalledTimes(2);
      expect(window.location.hash).toBe("");
      expect(session.activeNodeId).toBeNull();
      expect(session.activeSessionId).toBeNull();

      // Simulated browser back/forward via popstate + hashchange is idempotent and never pushes
      window.history.replaceState(null, "", formatSessionHash("node-1", "sess-1"));
      replaceSpy.mockClear();
      window.dispatchEvent(new PopStateEvent("popstate"));
      window.dispatchEvent(new HashChangeEvent("hashchange"));

      expect(session.activeNodeId).toBe("node-1");
      expect(session.activeSessionId).toBe("sess-1");
      expect(pushSpy).toHaveBeenCalledTimes(2);
      expect(replaceSpy).toHaveBeenCalledTimes(0);

      // Authoritative not_found frame clears reading state, and hash sync replaces URL without creating a history entry
      readingState.saveSnapshot(
        { nodeId: "node-1", sessionId: "sess-1", streamId: "stream-root" },
        makeSnapshot(),
      );
      session.handleFrame({
        type: "session.subscription_error",
        subId: session.activeSubId!,
        nodeId: "node-1",
        sessionId: "sess-1",
        code: "not_found",
      });
      nav.syncEffect(
        session.activeNodeId,
        session.activeSessionId,
        session.subscriptionError === "not_found",
      );
      expect(pushSpy).toHaveBeenCalledTimes(2);
      expect(replaceSpy).toHaveBeenCalledTimes(1);
      expect(window.location.hash).toBe("");
      expect(
        readingState.getSnapshot({
          nodeId: "node-1",
          sessionId: "sess-1",
          streamId: "stream-root",
        }),
      ).toBeUndefined();
    } finally {
      unmount();
      app.destroy();
    }
  });
});
