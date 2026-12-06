import { beforeEach, describe, expect, it, vi } from "vitest";
import { computeTextFingerprint } from "../../lib/feedReadingAnchor.js";
import { SessionNavigationController } from "../../lib/sessionNavigation.js";
import { formatSessionHash } from "../../lib/sessionRoute.js";
import {
  ReadingStateStore,
  type ReadingSnapshot,
} from "../readingState.svelte.js";
import { SessionStore } from "../session.svelte.js";

function createFakeTransport() {
  return {
    status: "connected",
    send: vi.fn(() => true),
  };
}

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
    store.saveSnapshot(addrB, makeSnapshot({ followBottom: true, anchor: null, nodeEpoch: "epoch-b" }));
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
});

describe("SessionNavigationController", () => {
  beforeEach(() => {
    window.history.replaceState(null, "", "/");
  });

  it("pushes one history entry for deliberate transitions and never duplicates on initial sync, technical updates, or back/forward", () => {
    const transport = createFakeTransport();
    const session = new SessionStore(transport);
    const readingState = new ReadingStateStore();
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

      // Technical not_found error replaces hash without creating a history entry and clears reading state
      readingState.saveSnapshot(
        { nodeId: "node-1", sessionId: "sess-1", streamId: "stream-root" },
        makeSnapshot(),
      );
      nav.syncEffect("node-1", "sess-1", true);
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
    }
  });
});
