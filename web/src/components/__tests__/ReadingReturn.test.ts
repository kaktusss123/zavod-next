import { mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import App from "../../App.svelte";
import { formatSessionHash } from "../../lib/sessionRoute.js";
import { LayoutStore } from "../../stores/layout.svelte.js";
import {
  buildSixtyParagraphEvents,
  clickSessionCard,
  createConnectedTestStores,
  deliverSnapshot,
  getFeedScroll,
  installReadingGeometryMock,
  makeMultiTurnEvents,
  makeSessionSummary,
  scrollElementToOffset,
  selectTextInElement,
  settleFrames,
  type ReadingGeometryMock,
} from "./readingFixtures.js";
import {
  activateSession,
  flushAll,
  makeRootStream,
  makeSession,
} from "./shellFixtures.js";

describe("Reading position return and browser history navigation", () => {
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

  it("pushes one history entry on 320px phone card switch so browser Back stays in the app and returns to the previous task", async () => {
    const stores = createConnectedTestStores();
    stores.shell.sessionsByNode["node-local"] = [
      ...stores.shell.sessionsByNode["node-local"],
      makeSessionSummary({
        id: "sess-2",
        nodeId: "node-local",
        title: "Second task",
      }),
    ];
    window.history.replaceState(
      null,
      "",
      formatSessionHash("node-local", "sess-1"),
    );

    const pushSpy = vi.spyOn(window.history, "pushState");
    const layout = new LayoutStore({ viewportWidth: 320, storage: null });

    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();
      expect(stores.session.activeSessionId).toBe("sess-1");
      expect(pushSpy).toHaveBeenCalledTimes(0);

      // Open left drawer on 320px phone and click Second task
      host
        .querySelector<HTMLButtonElement>('[data-testid="sidebar-open-btn"]')!
        .click();
      await flushAll();

      clickSessionCard(document.body, "node-local", "sess-2");
      await flushAll();

      expect(stores.session.activeSessionId).toBe("sess-2");
      expect(window.location.hash).toBe("#/nodes/node-local/sessions/sess-2");
      expect(pushSpy).toHaveBeenCalledTimes(1);

      // Browser Back returns to sess-1 without pushing another entry
      window.history.replaceState(
        null,
        "",
        formatSessionHash("node-local", "sess-1"),
      );
      window.dispatchEvent(new PopStateEvent("popstate"));
      await flushAll();

      expect(stores.session.activeSessionId).toBe("sess-1");
      expect(pushSpy).toHaveBeenCalledTimes(1);
    } finally {
      unmount(component);
    }
  });

  it("restores evicted turn 8 paragraph offset and Markdown selection across card click, background reply, width reflow, and two same-titled nodes", async () => {
    const stores = createConnectedTestStores();
    stores.shell.nodes = {
      ...stores.shell.nodes,
      "node-remote": {
        nodeId: "node-remote",
        name: "work-mac",
        role: "node",
        state: "online",
        nodeEpoch: "epoch-r1",
        capabilities: [],
      },
    };
    stores.shell.sessionsByNode = {
      "node-local": [
        makeSessionSummary({
          id: "sess-shared",
          nodeId: "node-local",
          title: "Identical Task Title",
          updatedAt: "2026-12-06T00:02:00Z",
        }),
      ],
      "node-remote": [
        makeSessionSummary({
          id: "sess-shared",
          nodeId: "node-remote",
          title: "Identical Task Title",
        }),
      ],
    };

    const events42 = makeMultiTurnEvents("sess-shared", "stream-root", 42, {
      anchorTurnNumber: 8,
    });
    const remoteEvents = makeMultiTurnEvents("sess-shared", "stream-root", 5);

    window.history.replaceState(
      null,
      "",
      formatSessionHash("node-local", "sess-shared"),
    );

    const layout = new LayoutStore({ viewportWidth: 1450, storage: null });
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();
      deliverSnapshot(stores, {
        nodeId: "node-local",
        sessionId: "sess-shared",
        title: "Identical Task Title",
        nodeEpoch: "epoch-1",
        events: events42,
      });
      await settleFrames();

      const feedScroll = getFeedScroll(host);
      // Scroll up to turn 8 (index 7) so it mounts and unpins from bottom
      feedScroll.scrollTop = 1000;
      feedScroll.dispatchEvent(new Event("scroll"));
      await settleFrames();

      const turn8El = host.querySelector<HTMLElement>('[data-turn-id="turn-8"]');
      expect(turn8El).not.toBeNull();
      const targetP = Array.from(turn8El!.querySelectorAll("p")).find((p) =>
        p.textContent?.includes("anchor38"),
      )!;
      expect(targetP).toBeDefined();

      // Adjust scroll so targetP is at +328px from the feed viewport top
      scrollElementToOffset(feedScroll, targetP, 328);
      await settleFrames();
      expect(
        Math.round(
          targetP.getBoundingClientRect().top -
            feedScroll.getBoundingClientRect().top,
        ),
      ).toBe(328);

      // Select "anchor38" inside targetP
      selectTextInElement(targetP, "anchor38");
      expect(window.getSelection()?.toString()).toBe("anchor38");

      // Simulate Chromium click on the same-titled card on node-remote:
      // pointerdown/mousedown clears selection BEFORE click fires!
      const remoteCardBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="session-card-node-remote-sess-shared"] button[data-session-select-btn="true"]',
      )!;
      remoteCardBtn.dispatchEvent(
        new MouseEvent("pointerdown", { bubbles: true }),
      );
      remoteCardBtn.dispatchEvent(
        new MouseEvent("mousedown", { bubbles: true }),
      );
      window.getSelection()?.removeAllRanges();
      document.dispatchEvent(new Event("selectionchange"));
      remoteCardBtn.click();
      await flushAll();

      deliverSnapshot(stores, {
        nodeId: "node-remote",
        sessionId: "sess-shared",
        title: "Identical Task Title",
        nodeEpoch: "epoch-r1",
        events: remoteEvents,
      });
      await settleFrames();
      expect(stores.session.activeNodeId).toBe("node-remote");

      // While away: width narrows (1450 -> 1220, reflowing heights by 1.35x) and turn 43 arrives on node-local
      geometry.setViewportWidthScale(1.35);
      layout.setViewportWidth(1220);
      const events43 = makeMultiTurnEvents("sess-shared", "stream-root", 43, {
        anchorTurnNumber: 8,
      });

      // Return via browser Back to node-local/sess-shared
      window.history.replaceState(
        null,
        "",
        formatSessionHash("node-local", "sess-shared"),
      );
      window.dispatchEvent(new PopStateEvent("popstate"));
      await flushAll();

      deliverSnapshot(stores, {
        nodeId: "node-local",
        sessionId: "sess-shared",
        title: "Identical Task Title",
        nodeEpoch: "epoch-1",
        events: events43,
      });
      await settleFrames(10);

      const restoredScroll = getFeedScroll(host);
      const restoredTurn8 = host.querySelector<HTMLElement>(
        '[data-turn-id="turn-8"]',
      );
      expect(restoredTurn8).not.toBeNull();
      const restoredP = Array.from(restoredTurn8!.querySelectorAll("p")).find(
        (p) => p.textContent?.includes("anchor38"),
      )!;
      expect(restoredP).toBeDefined();

      const restoredOffset =
        restoredP.getBoundingClientRect().top -
        restoredScroll.getBoundingClientRect().top;
      expect(Math.abs(restoredOffset - 328)).toBeLessThanOrEqual(2);
      expect(window.getSelection()?.toString()).toBe("anchor38");
      expect(
        host.querySelector('button[aria-label="К свежему тексту"]'),
      ).not.toBeNull();

      // Consciously clicking Jump to bottom resumes follow-bottom on next return
      host
        .querySelector<HTMLButtonElement>(
          'button[aria-label="К свежему тексту"]',
        )!
        .click();
      await settleFrames();
      expect(
        host.querySelector('button[aria-label="К свежему тексту"]'),
      ).toBeNull();

      remoteCardBtn.click();
      await flushAll();
      expect(
        stores.readingState.getSnapshot({
          nodeId: "node-local",
          sessionId: "sess-shared",
          streamId: "stream-root",
        })?.followBottom,
      ).toBe(true);
    } finally {
      unmount(component);
    }
  });

  it("preserves X-Ray disclosures and focus, cancels pending restore on route change, and reports missing target honestly", async () => {
    const stores = createConnectedTestStores();
    stores.shell.sessionsByNode["node-local"] = [
      ...stores.shell.sessionsByNode["node-local"],
      makeSessionSummary({
        id: "sess-2",
        nodeId: "node-local",
        title: "Other task",
      }),
    ];

    const eventsWithTools = makeMultiTurnEvents("sess-1", "stream-root", 12, {
      includeActionTurnNumber: 3,
    });
    activateSession(stores, eventsWithTools, { id: "sess-1", title: "Task 1" });

    const layout = new LayoutStore({ viewportWidth: 1365, storage: null });
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await settleFrames();

      const feedScroll = getFeedScroll(host);
      feedScroll.scrollTop = 400;
      feedScroll.dispatchEvent(new Event("scroll"));
      await settleFrames();

      // Expand action group and tool "more" in turn-3 and focus the "more" button
      const turn3 = host.querySelector<HTMLElement>('[data-turn-id="turn-3"]')!;
      turn3
        .querySelector<HTMLButtonElement>('[data-testid="turn-summary-fold"]')
        ?.click();
      await flushAll();
      turn3
        .querySelector<HTMLButtonElement>('[data-action-group-toggle="true"]')!
        .click();
      await flushAll();

      const moreBtn = turn3.querySelector<HTMLButtonElement>(
        '[data-focus-id="tool-more:tool-3"]',
      )!;
      moreBtn.click();
      moreBtn.focus();
      await flushAll();
      expect(document.activeElement).toBe(moreBtn);

      // Navigate away to sess-2
      clickSessionCard(host, "node-local", "sess-2");
      await flushAll();

      // Navigate back to sess-1 while loading, then immediately switch away before snapshot arrives
      clickSessionCard(host, "node-local", "sess-1");
      await flushAll();
      expect(stores.session.loading).toBe(true);
      const abortedSubId = stores.session.activeSubId;
      expect(abortedSubId).toBeTruthy();

      // Switch back to sess-2 before sess-1 finishes loading -> saved snapshot for sess-1 must stay intact
      clickSessionCard(host, "node-local", "sess-2");
      await flushAll();
      deliverSnapshot(stores, {
        nodeId: "node-local",
        sessionId: "sess-2",
        title: "Other task",
        nodeEpoch: "epoch-1",
        events: makeMultiTurnEvents("sess-2", "stream-root", 2),
      });
      await settleFrames();

      // Late stale snapshot from the cancelled sess-1 subscription must not alter the active sess-2 view
      stores.session.handleFrame({
        type: "session.snapshot",
        subId: abortedSubId!,
        nodeId: "node-local",
        sessionId: "sess-1",
        nodeEpoch: "epoch-1",
        seq: eventsWithTools.length,
        state: {
          session: makeSession({ id: "sess-1", title: "Task 1" }),
          streams: [makeRootStream({ sessionId: "sess-1" })],
          events: eventsWithTools,
          queue: [],
          dialogs: [],
          projects: [],
          sandboxRestartRequired: false,
        },
      });
      await settleFrames();
      expect(stores.session.activeSessionId).toBe("sess-2");
      expect(stores.session.session?.id).toBe("sess-2");

      const savedAfterAbort = stores.readingState.getSnapshot({
        nodeId: "node-local",
        sessionId: "sess-1",
        streamId: "stream-root",
      });
      expect(savedAfterAbort?.followBottom).toBe(false);
      expect(savedAfterAbort?.anchor?.turnId).toBeTruthy();

      // Return to sess-1 with turn-3 intact -> disclosures and focus restore
      clickSessionCard(host, "node-local", "sess-1");
      await flushAll();
      deliverSnapshot(stores, {
        nodeId: "node-local",
        sessionId: "sess-1",
        title: "Task 1",
        nodeEpoch: "epoch-1",
        events: eventsWithTools,
      });
      await settleFrames(8);

      const restoredMoreBtn = host.querySelector<HTMLButtonElement>(
        '[data-focus-id="tool-more:tool-3"]',
      )!;
      expect(restoredMoreBtn).not.toBeNull();
      expect(restoredMoreBtn.getAttribute("aria-expanded")).toBe("true");
      expect(document.activeElement).toBe(restoredMoreBtn);

      // Now switch away and return when the anchored turn is excluded after an epoch change
      const anchoredTurnNum = Number(
        savedAfterAbort?.anchor?.turnId.replace("turn-", "") ?? "3",
      );
      clickSessionCard(host, "node-local", "sess-2");
      await flushAll();

      clickSessionCard(host, "node-local", "sess-1");
      await flushAll();
      deliverSnapshot(stores, {
        nodeId: "node-local",
        sessionId: "sess-1",
        title: "Task 1",
        nodeEpoch: "epoch-2",
        events: makeMultiTurnEvents("sess-1", "stream-root", 12, {
          skipTurnNumber: anchoredTurnNum,
        }),
      });
      await settleFrames(8);

      const notice = host.querySelector<HTMLElement>(
        '[data-testid="reading-restore-notice"]',
      );
      expect(notice).not.toBeNull();
      expect(notice?.textContent).toContain("исходный ход отсутствует");
    } finally {
      unmount(component);
    }
  });

  it("reports non-exact return when paragraph 27 changes equal-length token without selection, while allowing streaming suffix growth", async () => {
    const stores = createConnectedTestStores();
    stores.shell.sessionsByNode["node-local"] = [
      ...stores.shell.sessionsByNode["node-local"],
      makeSessionSummary({
        id: "sess-2",
        nodeId: "node-local",
        title: "Second task",
      }),
    ];

    const originalP27 = "Paragraph 27 with marker point27 at the top edge.";
    const replacedP27 = "Paragraph 27 with marker other27 at the top edge.";
    const appendedP27 = `${replacedP27} Streaming continuation appended later.`;
    expect(originalP27.length).toBe(replacedP27.length);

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
        title: "Long answer",
        nodeEpoch: "epoch-1",
        events: buildSixtyParagraphEvents("sess-1", {
          paragraph27Text: originalP27,
        }),
      });
      await settleFrames();

      const feedScroll = getFeedScroll(host);
      const p27 = Array.from(host.querySelectorAll("p")).find((p) =>
        p.textContent?.includes("point27"),
      )!;
      expect(p27).toBeDefined();

      // Place paragraph 27 right at the top edge of the feed viewport without selection
      scrollElementToOffset(feedScroll, p27, 0);
      await settleFrames();
      expect(
        Math.round(
          p27.getBoundingClientRect().top -
            feedScroll.getBoundingClientRect().top,
        ),
      ).toBe(0);
      expect(
        host.querySelector('button[aria-label="К свежему тексту"]'),
      ).not.toBeNull();

      // Navigate away to sess-2
      clickSessionCard(host, "node-local", "sess-2");
      await flushAll();

      // Return when point27 is replaced by equal-length other27 -> notice appears and nearest block stays in view
      clickSessionCard(host, "node-local", "sess-1");
      await flushAll();
      deliverSnapshot(stores, {
        nodeId: "node-local",
        sessionId: "sess-1",
        title: "Long answer",
        nodeEpoch: "epoch-1",
        events: buildSixtyParagraphEvents("sess-1", {
          paragraph27Text: replacedP27,
        }),
      });
      await settleFrames(8);

      const notice = host.querySelector<HTMLElement>(
        '[data-testid="reading-restore-notice"]',
      );
      expect(notice).not.toBeNull();
      expect(notice?.textContent).toContain("Точный абзац изменился");

      // Nearest meaningful position stays at paragraph 27 near the top edge
      const restoredScroll = getFeedScroll(host);
      const fallbackP27 = Array.from(host.querySelectorAll("p")).find((p) =>
        p.textContent?.includes("other27"),
      )!;
      expect(fallbackP27).toBeDefined();
      const restoredOffset =
        fallbackP27.getBoundingClientRect().top -
        restoredScroll.getBoundingClientRect().top;
      expect(Math.abs(restoredOffset)).toBeLessThanOrEqual(2);

      // Navigate away again, then return with streaming suffix growth on the same paragraph -> exact match, no notice
      clickSessionCard(host, "node-local", "sess-2");
      await flushAll();

      clickSessionCard(host, "node-local", "sess-1");
      await flushAll();
      deliverSnapshot(stores, {
        nodeId: "node-local",
        sessionId: "sess-1",
        title: "Long answer",
        nodeEpoch: "epoch-1",
        events: buildSixtyParagraphEvents("sess-1", {
          paragraph27Text: appendedP27,
        }),
      });
      await settleFrames(8);

      expect(
        host.querySelector('[data-testid="reading-restore-notice"]'),
      ).toBeNull();
    } finally {
      unmount(component);
    }
  });
});
