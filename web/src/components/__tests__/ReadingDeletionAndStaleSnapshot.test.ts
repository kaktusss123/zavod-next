import { mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import App from "../../App.svelte";
import { formatSessionHash } from "../../lib/sessionRoute.js";
import { LayoutStore } from "../../stores/layout.svelte.js";
import {
  clickSessionCard,
  createConnectedTestStores,
  deliverSnapshot,
  getFeedScroll,
  installReadingGeometryMock,
  makeMultiTurnEvents,
  makeSessionSummary,
  settleFrames,
  type ReadingGeometryMock,
} from "./readingFixtures.js";
import { flushAll } from "./shellFixtures.js";

describe("Reading state survival on stale shell.snapshot and cleanup on real owner deletion", () => {
  let host: HTMLDivElement;
  let geometry: ReadingGeometryMock;

  beforeEach(() => {
    host = document.createElement("div");
    document.body.appendChild(host);
    window.history.replaceState(null, "", "/");
    geometry = installReadingGeometryMock();
  });

  afterEach(() => {
    host.remove();
    window.getSelection()?.removeAllRanges();
    geometry.restore();
    vi.restoreAllMocks();
  });

  it("keeps card and reading state on a forged stale full snapshot with smaller seq in the same epoch, then clears both on real owner deletion without re-saving on leave", async () => {
    const stores = createConnectedTestStores();
    const sess1Summary = makeSessionSummary({
      id: "sess-1",
      nodeId: "node-local",
      title: "Live task 1",
    });
    const sess2Summary = makeSessionSummary({
      id: "sess-2",
      nodeId: "node-local",
      title: "Live task 2",
    });

    stores.shell.handleFrame({
      type: "shell.snapshot",
      nodeId: "node-local",
      nodeEpoch: "epoch-1",
      seq: 10,
      items: [sess1Summary, sess2Summary],
    });

    const events1 = makeMultiTurnEvents("sess-1", "stream-root", 14, {
      includeActionTurnNumber: 3,
    });
    window.history.replaceState(
      null,
      "",
      formatSessionHash("node-local", "sess-1"),
    );

    const layout = new LayoutStore({ viewportWidth: 1365, storage: null });
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();
      deliverSnapshot(stores, {
        nodeId: "node-local",
        sessionId: "sess-1",
        title: "Live task 1",
        nodeEpoch: "epoch-1",
        events: events1,
      });
      await settleFrames();

      // Scroll up and expand an X-Ray action group on sess-1
      const feedScroll = getFeedScroll(host);
      feedScroll.scrollTop = 350;
      feedScroll.dispatchEvent(new Event("scroll"));
      await settleFrames();

      const turn3 = host.querySelector<HTMLElement>('[data-turn-id="turn-3"]')!;
      turn3
        .querySelector<HTMLButtonElement>('[data-testid="turn-summary-fold"]')
        ?.click();
      await flushAll();
      turn3
        .querySelector<HTMLButtonElement>('[data-action-group-toggle="true"]')!
        .click();
      await flushAll();

      const addr1 = {
        nodeId: "node-local",
        sessionId: "sess-1",
        streamId: "stream-root",
      };

      // Switch to sess-2 so sess-1's reading position is stored, then return to sess-1
      clickSessionCard(host, "node-local", "sess-2");
      await flushAll();
      expect(stores.readingState.getSnapshot(addr1)?.followBottom).toBe(false);
      expect(
        Object.keys(stores.readingState.getDisclosures(addr1).expandedGroups)
          .length,
      ).toBe(1);

      // 1. Forged stale full snapshot (same epoch, smaller seq=9) omitting sess-1
      stores.shell.handleFrame({
        type: "shell.snapshot",
        nodeId: "node-local",
        nodeEpoch: "epoch-1",
        seq: 9,
        items: [sess2Summary],
      });
      await flushAll();

      expect(
        host.querySelector('[data-testid="session-card-node-local-sess-1"]'),
      ).not.toBeNull();
      expect(stores.readingState.getSnapshot(addr1)?.followBottom).toBe(false);
      expect(
        Object.keys(stores.readingState.getDisclosures(addr1).expandedGroups)
          .length,
      ).toBe(1);

      // Re-open sess-1 so its StreamFeed is actively mounted
      clickSessionCard(host, "node-local", "sess-1");
      await flushAll();
      deliverSnapshot(stores, {
        nodeId: "node-local",
        sessionId: "sess-1",
        title: "Live task 1",
        nodeEpoch: "epoch-1",
        events: events1,
      });
      await settleFrames(8);

      // 2. Real owner deletion of sess-1 via accepted shell.delta
      stores.shell.handleFrame({
        type: "shell.delta",
        nodeId: "node-local",
        nodeEpoch: "epoch-1",
        seq: 11,
        removedIds: ["sess-1"],
        upserts: [],
      });
      await flushAll();

      expect(
        host.querySelector('[data-testid="session-card-node-local-sess-1"]'),
      ).toBeNull();
      expect(stores.readingState.getSnapshot(addr1)).toBeUndefined();
      expect(
        Object.keys(stores.readingState.getDisclosures(addr1).expandedGroups)
          .length,
      ).toBe(0);

      // Leaving the deleted session (even before not_found unmounts the feed) must NOT re-save its state
      clickSessionCard(host, "node-local", "sess-2");
      await flushAll();
      expect(stores.readingState.getSnapshot(addr1)).toBeUndefined();
      expect(
        Object.keys(stores.readingState.getDisclosures(addr1).expandedGroups)
          .length,
      ).toBe(0);
    } finally {
      unmount(component);
      stores.destroy();
    }
  });
});
