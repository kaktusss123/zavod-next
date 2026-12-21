import { mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import App from "../../../App.svelte";
import type { NodeInfo, SessionSummary } from "../../../gen/client.js";
import type { ZavodApi } from "../../../lib/api.js";
import type { AppStores } from "../../../stores/app.svelte.js";
import { LayoutStore } from "../../../stores/layout.svelte.js";
import {
  activateSession,
  createTestStores,
  flushAll,
  makeSession,
} from "../../__tests__/shellFixtures.js";

function makeSummary(
  nodeId: string,
  id: string,
  overrides: Partial<SessionSummary> = {},
): SessionSummary {
  return {
    id,
    nodeId,
    title: `Task ${id}`,
    harness: "codex",
    status: "idle",
    queuePaused: false,
    hasUncertain: false,
    pendingDialogsCount: 0,
    queuedCount: 0,
    archive: { revision: 3, requiresConfirmation: false },
    createdAt: "2026-12-06T00:00:00Z",
    updatedAt: "2026-12-06T00:00:00Z",
    ...overrides,
  };
}

function makeRemoteNode(nodeId: string, name: string): NodeInfo {
  return {
    nodeId,
    name,
    role: "node",
    state: "online",
    nodeEpoch: `epoch-${nodeId}`,
    capabilities: [],
  };
}

function sendSnapshot(
  stores: AppStores,
  nodeId: string,
  items: SessionSummary[],
  seq = 1,
  nodeEpoch = nodeId === "node-local" ? "epoch-1" : `epoch-${nodeId}`,
): void {
  stores.shell.handleFrame({
    type: "shell.snapshot",
    nodeId,
    nodeEpoch,
    seq,
    items,
  });
}

function sendDelta(
  stores: AppStores,
  nodeId: string,
  seq: number,
  upserts: SessionSummary[],
  removedIds: string[] = [],
  nodeEpoch = nodeId === "node-local" ? "epoch-1" : `epoch-${nodeId}`,
): void {
  stores.shell.handleFrame({
    type: "shell.delta",
    nodeId,
    nodeEpoch,
    seq,
    upserts,
    removedIds,
  });
}

function setScrollGeometry(
  el: HTMLElement,
  clientHeight: number,
  scrollHeight: number,
): void {
  Object.defineProperty(el, "clientHeight", { configurable: true, value: clientHeight });
  Object.defineProperty(el, "scrollHeight", { configurable: true, value: scrollHeight });
}

function makeDomRect(top: number, height: number): DOMRect {
  return {
    top,
    bottom: top + height,
    left: 0,
    right: 260,
    width: 260,
    height,
    x: 0,
    y: top,
    toJSON: () => ({}),
  };
}

function mockListViewportRects(
  scroller: HTMLElement,
  viewportTop: number,
  viewportHeight: number,
): { restore: () => void } {
  const origGetRect = HTMLElement.prototype.getBoundingClientRect;
  const spy = vi
    .spyOn(HTMLElement.prototype, "getBoundingClientRect")
    .mockImplementation(function (this: HTMLElement): DOMRect {
      if (this === scroller) {
        return makeDomRect(viewportTop, viewportHeight);
      }
      if (
        this.matches('button[data-session-select-btn="true"]') &&
        scroller.contains(this)
      ) {
        const buttons = Array.from(
          scroller.querySelectorAll<HTMLElement>(
            'button[data-session-select-btn="true"]',
          ),
        );
        const idx = buttons.indexOf(this);
        if (idx >= 0) {
          return makeDomRect(viewportTop + idx * 64 - scroller.scrollTop, 56);
        }
      }
      return origGetRect.call(this);
    });
  return { restore: () => spy.mockRestore() };
}

function scrollTo(el: HTMLElement, top: number): void {
  el.scrollTop = top;
  el.dispatchEvent(new Event("scroll"));
}

async function typeInto(input: HTMLInputElement, value: string): Promise<void> {
  input.value = value;
  input.dispatchEvent(new Event("input", { bubbles: true }));
  await flushAll();
}

async function clickWithFocus(el: HTMLElement): Promise<void> {
  el.focus();
  el.click();
  await flushAll();
}

function q<T extends HTMLElement = HTMLElement>(root: ParentNode, testId: string): T {
  return root.querySelector<T>(`[data-testid="${testId}"]`)!;
}

function isSidebarHeaderButton(root: ParentNode, el: Element | null): boolean {
  return (
    el !== null &&
    ["sidebar-collapse-btn", "sidebar-search-btn", "sidebar-new-session-btn"].some(
      (id) => root.querySelector(`[data-testid="${id}"]`) === el,
    )
  );
}

describe("Sidebar list survival, scroll restoration, and filter focus recovery", () => {
  let host: HTMLDivElement;

  beforeEach(() => {
    host = document.createElement("div");
    document.body.appendChild(host);
    window.history.replaceState(null, "", "/");
  });

  afterEach(() => {
    host.remove();
    vi.restoreAllMocks();
  });

  async function withMountedApp(
    stores: AppStores,
    viewportWidth: number,
    run: (ctx: { layout: LayoutStore; root: HTMLElement }) => Promise<void>,
  ): Promise<void> {
    const layout = new LayoutStore({ viewportWidth, storage: null });
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });
    try {
      await flushAll();
      let root: HTMLElement = host;
      if (layout.isOverlay) {
        q<HTMLButtonElement>(host, "sidebar-open-btn").click();
        await flushAll();
        root = q<HTMLElement>(document.body, "left-drawer");
      }
      await run({ layout, root });
    } finally {
      unmount(component);
      stores.destroy();
    }
  }

  it("keeps running cards newest-created first across activity updates until their group changes", async () => {
    const stores = createTestStores();
    const older = makeSummary("node-local", "a", { status: "running" });
    const newer = makeSummary("node-local", "b", {
      status: "running",
      createdAt: "2026-12-06T01:00:00Z",
      updatedAt: "2026-12-06T01:00:00Z",
    });
    sendSnapshot(stores, "node-local", [older, newer]);

    await withMountedApp(stores, 1365, async ({ root }) => {
      const cards = () => Array.from(root.querySelectorAll("[data-session-card-key]"));
      const a = q(root, "session-card-node-local-a");
      const b = q(root, "session-card-node-local-b");
      expect(cards()).toEqual([b, a]);

      sendDelta(stores, "node-local", 2, [{ ...older, updatedAt: "2026-12-06T02:00:00Z" }]);
      await flushAll();
      expect(cards()).toEqual([b, a]);

      sendDelta(stores, "node-local", 3, [{ ...older, pendingDialogsCount: 1 }]);
      await flushAll();
      expect(cards()).toEqual([a, b]);
    });
  });

  it("restores main list, scroll, and visible focus when restoring the last archived task from fullscreen archive with async PATCH", async () => {
    let resolvePatch!: (session: ReturnType<typeof makeSession>) => void;
    const patchSession = vi.fn<ZavodApi["patchSession"]>().mockImplementationOnce(
      () => new Promise((resolve) => (resolvePatch = resolve)),
    );
    const stores = createTestStores({ patchSession });
    sendSnapshot(stores, "node-local", [
      makeSummary("node-local", "active-1", { title: "Active 1" }),
      makeSummary("node-local", "active-2", { title: "Active 2" }),
      makeSummary("node-local", "arch-1", {
        title: "Last archived",
        archivedAt: "2026-12-06T01:00:00Z",
        archive: { revision: 4, requiresConfirmation: false },
      }),
    ]);

    await withMountedApp(stores, 1365, async ({ root }) => {
      scrollTo(q(root, "sidebar-main-list"), 140);
      await clickWithFocus(q(root, "archive-group-toggle"));
      await clickWithFocus(q(root, "archive-expand-toggle"));
      expect(root.querySelector('[data-testid="sidebar-main-list"]')).toBeNull();

      await clickWithFocus(q(root, "session-restore-btn-node-local-arch-1"));
      expect(document.activeElement).not.toBe(document.body);

      resolvePatch(makeSession({ id: "arch-1", title: "Last archived", archiveRevision: 5 }));
      sendDelta(stores, "node-local", 2, [
        makeSummary("node-local", "arch-1", {
          title: "Last archived",
          archive: { revision: 5, requiresConfirmation: false },
        }),
      ]);
      await flushAll();

      expect(root.querySelector('[data-testid="archive-section"]')).toBeNull();
      const mainList = q<HTMLDivElement>(root, "sidebar-main-list");
      expect(mainList.scrollTop).toBe(140);
      expect(mainList.querySelectorAll('[data-session-select-btn="true"]').length).toBe(3);
      expect(stores.archive.archiveExpanded).toBe(false);
      expect(isSidebarHeaderButton(root, document.activeElement)).toBe(true);

      // Archiving another task later must not hijack back into fullscreen archive.
      sendDelta(stores, "node-local", 3, [
        makeSummary("node-local", "active-2", {
          title: "Active 2",
          archivedAt: "2026-12-06T03:00:00Z",
        }),
      ]);
      await flushAll();
      expect(root.querySelector('[data-testid="sidebar-main-list"]')).not.toBeNull();
      expect(root.querySelector('[data-testid="archive-section"]')).not.toBeNull();
    });
  });

  it.each([
    ["desktop", 1365],
    ["phone", 390],
  ] as const)(
    "focuses a visible header button without losing scrollTop=750 when the last archived item disappears externally (%s)",
    async (_label, width) => {
      const stores = createTestStores();
      const active = Array.from({ length: 20 }, (_, i) =>
        makeSummary("node-local", `act-${i + 1}`, {
          updatedAt: new Date(Date.UTC(2026, 11, 6, 12, 0, 50 - i)).toISOString(),
        }),
      );
      sendSnapshot(stores, "node-local", [
        ...active,
        makeSummary("node-local", "arch-1", { archivedAt: "2026-12-06T01:00:00Z" }),
      ]);

      await withMountedApp(stores, width, async ({ root }) => {
        const mainBefore = q<HTMLDivElement>(root, "sidebar-main-list");
        setScrollGeometry(mainBefore, 300, 1400);
        scrollTo(mainBefore, 750);

        await clickWithFocus(q(root, "archive-group-toggle"));
        if (width === 1365) await clickWithFocus(q(root, "archive-expand-toggle"));
        expect(root.querySelector('[data-testid="sidebar-main-list"]')).toBeNull();
        const archiveInput = q<HTMLInputElement>(root, "archive-filter-input");
        archiveInput.focus();
        expect(document.activeElement).toBe(archiveInput);

        sendDelta(stores, "node-local", 2, [], ["arch-1"]);
        await flushAll();

        const mainAfter = q<HTMLDivElement>(root, "sidebar-main-list");
        expect(root.querySelector('[data-testid="archive-section"]')).toBeNull();
        expect(stores.archive.archiveExpanded).toBe(false);
        expect(mainAfter.scrollTop).toBe(750);
        expect(isSidebarHeaderButton(root, document.activeElement)).toBe(true);
        expect(mainAfter.contains(document.activeElement)).toBe(false);
      });
    },
  );

  it("preserves Composer focus on external unarchive and keeps main list visible when collapsed archive has stale archiveExpanded", async () => {
    const stores = createTestStores();
    sendSnapshot(stores, "node-local", [
      makeSummary("node-local", "active-1"),
      makeSummary("node-local", "arch-1", { archivedAt: "2026-12-06T01:00:00Z" }),
    ]);
    activateSession(stores, [], { id: "active-1" });

    await withMountedApp(stores, 1365, async ({ root }) => {
      await clickWithFocus(q(root, "archive-group-toggle"));
      await clickWithFocus(q(root, "archive-expand-toggle"));
      const composer = host.querySelector<HTMLTextAreaElement>(
        '[data-testid="composer-region"] textarea',
      )!;
      composer.focus();

      sendDelta(stores, "node-local", 2, [
        makeSummary("node-local", "arch-1", { status: "running" }),
      ]);
      await flushAll();
      expect(root.querySelector('[data-testid="sidebar-main-list"]')).not.toBeNull();
      expect(document.activeElement).toBe(composer);

      sendDelta(stores, "node-local", 3, [
        makeSummary("node-local", "arch-2", { archivedAt: "2026-12-06T02:00:00Z" }),
      ]);
      stores.archive.archiveOpen = false;
      stores.archive.archiveExpanded = true;
      await flushAll();
      expect(root.querySelector('[data-testid="sidebar-main-list"]')).not.toBeNull();
    });
  });

  it("recovers focus when a focused card disappears under local archive filter or moves from archive to active during global search", async () => {
    const stores = createTestStores();
    sendSnapshot(stores, "node-local", [
      makeSummary("node-local", "act-1", { title: "Alpha active" }),
      makeSummary("node-local", "arch-1", {
        title: "Needle archived",
        archivedAt: "2026-12-06T02:00:00Z",
      }),
      makeSummary("node-local", "arch-2", {
        title: "Other archived",
        archivedAt: "2026-12-06T01:00:00Z",
      }),
    ]);

    await withMountedApp(stores, 1365, async ({ root }) => {
      // 1. Local archive filter: focused card disappears externally while archive stays open with no matches.
      await clickWithFocus(q(root, "archive-group-toggle"));
      const archiveInput = q<HTMLInputElement>(root, "archive-filter-input");
      await typeInto(archiveInput, "Needle");
      const arch1Btn = root.querySelector<HTMLButtonElement>(
        '[data-testid="session-card-node-local-arch-1"] [data-session-select-btn="true"]',
      )!;
      arch1Btn.focus();
      expect(document.activeElement).toBe(arch1Btn);

      sendDelta(stores, "node-local", 2, [
        makeSummary("node-local", "arch-1", { title: "Needle archived" }),
      ]);
      await flushAll();

      expect(root.querySelector('[data-testid="archive-empty-filter"]')).not.toBeNull();
      expect(document.activeElement).toBe(archiveInput);

      // 2. Global search: focused archived card moves to active externally -> focus follows relocated card.
      stores.archive.searchOpen = true;
      await flushAll();
      const globalInput = root.querySelector<HTMLInputElement>(
        '[data-testid="sidebar-filter-bar"] input',
      )!;
      await typeInto(globalInput, "Other");
      const arch2Btn = root.querySelector<HTMLButtonElement>(
        '[data-testid="session-card-node-local-arch-2"] [data-session-select-btn="true"]',
      )!;
      arch2Btn.focus();

      sendDelta(stores, "node-local", 3, [
        makeSummary("node-local", "arch-2", { title: "Other archived" }),
      ]);
      await flushAll();

      const relocatedBtn = root.querySelector<HTMLButtonElement>(
        '[data-testid="session-card-node-local-arch-2"] [data-session-select-btn="true"]',
      )!;
      expect(relocatedBtn).not.toBeNull();
      expect(document.activeElement).toBe(relocatedBtn);
      expect(document.querySelector('[data-testid="session-card-summary-tooltip"]')).toBeNull();

      // 3. Global search: last matching card deleted externally -> focus recovers to global search input.
      sendDelta(stores, "node-local", 4, [], ["arch-2"]);
      await flushAll();
      expect(root.querySelector('[data-testid="sidebar-empty-filter"]')).not.toBeNull();
      expect(document.activeElement).toBe(globalInput);
    });
  });

  it("preserves fullscreen archive across empty local search, global search, node-filter round-trip, and closed/reopened sidebar", async () => {
    const stores = createTestStores();
    stores.shell.nodes["node-vm"] = makeRemoteNode("node-vm", "Домашняя VM");
    sendSnapshot(stores, "node-local", [makeSummary("node-local", "local-1", { title: "Local" })]);
    sendSnapshot(stores, "node-vm", [
      makeSummary("node-vm", "vm-active", { title: "VM active" }),
      makeSummary("node-vm", "vm-arch-1", { title: "VM arch 1", archivedAt: "2026-12-06T02:00:00Z" }),
      makeSummary("node-vm", "vm-arch-2", { title: "VM arch 2", archivedAt: "2026-12-06T01:00:00Z" }),
    ]);

    await withMountedApp(stores, 1365, async ({ layout, root }) => {
      await clickWithFocus(q(root, "archive-group-toggle"));
      await clickWithFocus(q(root, "archive-expand-toggle"));
      const archiveScroll = q<HTMLDivElement>(root, "archive-scroll-list");
      scrollTo(archiveScroll, 160);

      // Empty local search keeps archive expanded and restores scroll on clear.
      const archiveInput = q<HTMLInputElement>(root, "archive-filter-input");
      await typeInto(archiveInput, "does-not-match");
      expect(root.querySelector('[data-testid="archive-empty-filter"]')).not.toBeNull();
      expect(root.querySelector('[data-testid="sidebar-main-list"]')).toBeNull();
      await typeInto(archiveInput, "");
      expect(archiveScroll.scrollTop).toBe(160);

      // Global search shows unified list; clear returns to expanded archive with scroll.
      stores.archive.searchOpen = true;
      await flushAll();
      await typeInto(root.querySelector<HTMLInputElement>('[data-testid="sidebar-filter-bar"] input')!, "VM");
      expect(root.querySelector('[data-testid="sidebar-main-list"]')).not.toBeNull();
      await clickWithFocus(q(root, "sidebar-filter-clear"));
      expect(root.querySelector('[data-testid="sidebar-main-list"]')).toBeNull();
      expect(q<HTMLDivElement>(root, "archive-scroll-list").scrollTop).toBe(160);

      // Node filter to node-local (0 archived) shows main list and returns focus to switcher toggle.
      const switcherToggle = q<HTMLButtonElement>(root, "node-switcher-toggle");
      await clickWithFocus(switcherToggle);
      await clickWithFocus(q(root, "node-option-node-local"));
      expect(root.querySelector('[data-testid="sidebar-main-list"]')).not.toBeNull();
      expect(document.activeElement).toBe(switcherToggle);

      // Returning to "all" restores fullscreen archive and its scroll position.
      await clickWithFocus(switcherToggle);
      await clickWithFocus(q(root, "node-option-all"));
      expect(root.querySelector('[data-testid="sidebar-main-list"]')).toBeNull();
      expect(q<HTMLDivElement>(root, "archive-scroll-list").scrollTop).toBe(160);

      // Closing sidebar, deleting all archived items remotely, and reopening shows main list.
      layout.closeLeft();
      await flushAll();
      sendDelta(stores, "node-vm", 2, [], ["vm-arch-1", "vm-arch-2"]);
      await flushAll();
      layout.openLeft();
      await flushAll();
      expect(root.querySelector('[data-testid="archive-section"]')).toBeNull();
      expect(root.querySelector('[data-testid="sidebar-main-list"]')).not.toBeNull();
      expect(stores.archive.archiveExpanded).toBe(false);
    });
  });

  it.each([
    ["global", 0, 185],
    ["archive", 0, 215],
  ] as const)(
    "restores zero and non-zero scroll for %s filter without resetting on deltas or extra keystrokes",
    async (mode, zeroTop, savedTop) => {
      const stores = createTestStores();
      const active = Array.from({ length: 15 }, (_, i) =>
        makeSummary("node-local", `act-${i + 1}`, {
          title: `Active match ${i + 1}`,
          updatedAt: new Date(Date.UTC(2026, 11, 6, 12, 0, 50 - i)).toISOString(),
        }),
      );
      const archived = Array.from({ length: 15 }, (_, i) =>
        makeSummary("node-local", `arch-${i + 1}`, {
          title: `Archived match ${i + 1}`,
          archivedAt: new Date(Date.UTC(2026, 11, 5, 12, 0, 50 - i)).toISOString(),
        }),
      );
      sendSnapshot(stores, "node-local", [...active, ...archived]);

      await withMountedApp(stores, 1365, async ({ root }) => {
        if (mode === "global") {
          stores.archive.searchOpen = true;
          await flushAll();
        } else {
          await clickWithFocus(q(root, "archive-group-toggle"));
        }
        const scroller = q<HTMLDivElement>(
          root,
          mode === "global" ? "sidebar-main-list" : "archive-scroll-list",
        );
        const input =
          mode === "global"
            ? root.querySelector<HTMLInputElement>('[data-testid="sidebar-filter-bar"] input')!
            : q<HTMLInputElement>(root, "archive-filter-input");
        const clearId = mode === "global" ? "sidebar-filter-clear" : "archive-filter-clear";
        setScrollGeometry(scroller, 240, 1000);

        for (const baseline of [zeroTop, savedTop]) {
          scrollTo(scroller, baseline);
          sendDelta(stores, "node-local", baseline === 0 ? 2 : 3, [
            mode === "global"
              ? makeSummary("node-local", "act-1", { title: "Active match 1 updated" })
              : makeSummary("node-local", "arch-1", {
                  title: "Archived match 1 updated",
                  archivedAt: "2026-12-05T12:00:50Z",
                }),
          ]);
          await flushAll();
          expect(scroller.scrollTop).toBe(baseline);

          await typeInto(input, "match");
          expect(scroller.scrollTop).toBe(0);
          scrollTo(scroller, 310);

          // Additional keystroke while already filtering must not force scrollTop back to 0.
          await typeInto(input, "match ");
          expect(scroller.scrollTop).toBe(310);

          await clickWithFocus(q(root, clearId));
          expect(scroller.scrollTop).toBe(baseline);
          expect(document.activeElement).toBe(input);
        }
      });
    },
  );

  it("handles Escape cleanly in global and archive filter inputs", async () => {
    const stores = createTestStores();
    sendSnapshot(stores, "node-local", [
      makeSummary("node-local", "act-1", { title: "Alpha active" }),
      makeSummary("node-local", "arch-1", {
        title: "Beta archived",
        archivedAt: "2026-12-06T01:00:00Z",
      }),
    ]);

    await withMountedApp(stores, 1365, async ({ root }) => {
      const searchBtn = q<HTMLButtonElement>(root, "sidebar-search-btn");
      stores.archive.searchOpen = true;
      await flushAll();
      const globalInput = root.querySelector<HTMLInputElement>(
        '[data-testid="sidebar-filter-bar"] input',
      )!;
      globalInput.focus();
      await typeInto(globalInput, "Alpha");

      globalInput.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
      await flushAll();
      expect(stores.archive.searchQuery).toBe("");
      expect(document.activeElement).toBe(globalInput);

      globalInput.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
      await flushAll();
      expect(root.querySelector('[data-testid="sidebar-filter-bar"]')).toBeNull();
      expect(document.activeElement).toBe(searchBtn);

      await clickWithFocus(q(root, "archive-group-toggle"));
      const archiveInput = q<HTMLInputElement>(root, "archive-filter-input");
      archiveInput.focus();
      await typeInto(archiveInput, "Beta");
      archiveInput.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
      await flushAll();
      expect(stores.archive.archiveQuery).toBe("");
      expect(document.activeElement).toBe(archiveInput);
    });
  });

  it("keeps focus visible and preserves scroll when a focused card or neighbor relocates off-screen in global search or archive", async () => {
    const stores = createTestStores();
    const active = Array.from({ length: 38 }, (_, i) =>
      makeSummary("node-local", `qa-${i + 1}`, {
        title: `QA active ${i + 1}`,
        updatedAt: new Date(Date.UTC(2026, 11, 6, 12, 0, 50 - i)).toISOString(),
      }),
    );
    const archived = [
      ...Array.from({ length: 24 }, (_, i) =>
        makeSummary("node-local", `arch-day-${i + 1}`, {
          title: `Archive item ${i + 1}`,
          archivedAt: new Date(Date.UTC(2026, 11, 6, 11, 0, 50 - i)).toISOString(),
        }),
      ),
      makeSummary("node-local", "qa-arch-1", {
        title: "QA archived 1",
        archivedAt: "2026-12-04T02:00:00Z",
        updatedAt: "2026-12-04T02:00:00Z",
      }),
      makeSummary("node-local", "qa-arch-2", {
        title: "QA archived 2",
        archivedAt: "2026-12-04T01:00:00Z",
        updatedAt: "2026-12-04T01:00:00Z",
      }),
    ];
    sendSnapshot(stores, "node-local", [...active, ...archived]);

    await withMountedApp(stores, 1365, async ({ root }) => {
      const mainList = q<HTMLDivElement>(root, "sidebar-main-list");
      setScrollGeometry(mainList, 720, 2600);
      scrollTo(mainList, 320);

      stores.archive.searchOpen = true;
      await flushAll();
      const globalInput = root.querySelector<HTMLInputElement>(
        '[data-testid="sidebar-filter-bar"] input',
      )!;
      await typeInto(globalInput, "QA");
      scrollTo(mainList, 1944);

      const mainRects = mockListViewportRects(mainList, 140, 720);
      const qaArch2Btn = root.querySelector<HTMLButtonElement>(
        '[data-testid="session-card-node-local-qa-arch-2"] [data-session-select-btn="true"]',
      )!;
      qaArch2Btn.focus();
      expect(document.activeElement).toBe(qaArch2Btn);

      // External restore moves qa-arch-2 to top of active matches (off-screen) -> visible neighbor qa-arch-1 gets focus.
      sendDelta(stores, "node-local", 2, [
        makeSummary("node-local", "qa-arch-2", {
          title: "QA archived 2",
          updatedAt: "2026-12-06T13:00:00Z",
        }),
      ]);
      await flushAll();

      const qaArch1Btn = root.querySelector<HTMLButtonElement>(
        '[data-testid="session-card-node-local-qa-arch-1"] [data-session-select-btn="true"]',
      )!;
      expect(document.activeElement).toBe(qaArch1Btn);
      expect(mainList.scrollTop).toBe(1944);

      // External restore moves the last archived match qa-arch-1 to top (off-screen) with no visible neighbor -> global search input.
      sendDelta(stores, "node-local", 3, [
        makeSummary("node-local", "qa-arch-1", {
          title: "QA archived 1",
          updatedAt: "2026-12-06T13:01:00Z",
        }),
      ]);
      await flushAll();

      expect(document.activeElement).toBe(globalInput);
      expect(mainList.scrollTop).toBe(1944);
      mainRects.restore();

      // Clearing global filter restores saved normal main-list scroll position.
      await clickWithFocus(q(root, "sidebar-filter-clear"));
      expect(mainList.scrollTop).toBe(320);

      // Archive region: both focused card and its neighbor relocate off-screen -> recovers to visible archive toggle.
      await clickWithFocus(q(root, "archive-group-toggle"));
      const archiveScroll = q<HTMLDivElement>(root, "archive-scroll-list");
      setScrollGeometry(archiveScroll, 300, 1800);
      scrollTo(archiveScroll, 1340);

      // Move arch-day-24 into an older day group so we have a distinct bottom card with neighbor arch-day-23.
      sendDelta(stores, "node-local", 4, [
        makeSummary("node-local", "arch-day-24", {
          title: "Archive item 24",
          archivedAt: "2026-12-03T01:00:00Z",
        }),
      ]);
      await flushAll();

      const archiveRects = mockListViewportRects(archiveScroll, 400, 300);
      const bottomArchiveBtn = root.querySelector<HTMLButtonElement>(
        '[data-testid="session-card-node-local-arch-day-24"] [data-session-select-btn="true"]',
      )!;
      bottomArchiveBtn.focus();
      expect(document.activeElement).toBe(bottomArchiveBtn);

      sendDelta(stores, "node-local", 5, [
        makeSummary("node-local", "arch-day-24", {
          title: "Archive item 24",
          archivedAt: "2026-12-06T13:05:00Z",
        }),
        makeSummary("node-local", "arch-day-23", {
          title: "Archive item 23",
          archivedAt: "2026-12-06T13:04:00Z",
        }),
      ]);
      await flushAll();

      expect(document.activeElement).toBe(q(root, "archive-group-toggle"));
      expect(archiveScroll.scrollTop).toBe(1340);
      archiveRects.restore();
    });
  });

  it.each([
    ["desktop", 1365],
    ["phone", 390],
  ] as const)(
    "steps Escape sequentially through query, status filter, and close without dismissing the sidebar (%s)",
    async (_label, width) => {
      const stores = createTestStores();
      sendSnapshot(stores, "node-local", [
        makeSummary("node-local", "act-1", { title: "Alpha running", status: "running" }),
        makeSummary("node-local", "act-2", { title: "Beta idle", status: "idle" }),
      ]);

      await withMountedApp(stores, width, async ({ layout, root }) => {
        const searchBtn = q<HTMLButtonElement>(root, "sidebar-search-btn");
        const getRunningBtn = () =>
          Array.from(
            root.querySelectorAll<HTMLButtonElement>('[data-testid="sidebar-status-filters"] button'),
          ).find((btn) => btn.textContent?.trim() === "Работа")!;
        const pressEscape = async (target: HTMLElement) => {
          target.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
          await flushAll();
        };

        stores.archive.searchOpen = true;
        await flushAll();
        const globalInput = root.querySelector<HTMLInputElement>(
          '[data-testid="sidebar-filter-bar"] input',
        )!;
        await typeInto(globalInput, "Alpha");
        await clickWithFocus(getRunningBtn());
        globalInput.focus();

        // 1. Query -> 2. Status filter -> 3. Close bar without closing overlay sidebar.
        await pressEscape(globalInput);
        expect(stores.archive.searchQuery).toBe("");
        expect(stores.archive.statusFilter).toBe("running");
        expect(document.activeElement).toBe(globalInput);

        await pressEscape(globalInput);
        expect(stores.archive.statusFilter).toBe("all");
        expect(document.activeElement).toBe(globalInput);

        await pressEscape(globalInput);
        expect(root.querySelector('[data-testid="sidebar-filter-bar"]')).toBeNull();
        expect(document.activeElement).toBe(searchBtn);
        if (layout.isOverlay) expect(layout.leftOpen).toBe(true);

        // Escape from status filter button clears filter first, then closes bar.
        stores.archive.searchOpen = true;
        await flushAll();
        const runningBtn = getRunningBtn();
        await clickWithFocus(runningBtn);
        await pressEscape(runningBtn);
        expect(stores.archive.statusFilter).toBe("all");
        expect(root.querySelector('[data-testid="sidebar-filter-bar"]')).not.toBeNull();
        expect(document.activeElement).toBe(runningBtn);
        await pressEscape(runningBtn);
        expect(root.querySelector('[data-testid="sidebar-filter-bar"]')).toBeNull();
        expect(document.activeElement).toBe(searchBtn);
        if (layout.isOverlay) expect(layout.leftOpen).toBe(true);

        // Escape from clear button with only status filter recovers focus to input.
        stores.archive.searchOpen = true;
        await flushAll();
        await clickWithFocus(getRunningBtn());
        const clearBtn = q<HTMLButtonElement>(root, "sidebar-filter-clear");
        clearBtn.focus();
        await pressEscape(clearBtn);
        expect(stores.archive.statusFilter).toBe("all");
        const activeInput = root.querySelector<HTMLInputElement>(
          '[data-testid="sidebar-filter-bar"] input',
        )!;
        expect(document.activeElement).toBe(activeInput);

        // Escape from clear button with only query recovers focus to input.
        await typeInto(activeInput, "Alpha");
        const queryClearBtn = q<HTMLButtonElement>(root, "sidebar-filter-clear");
        queryClearBtn.focus();
        await pressEscape(queryClearBtn);
        expect(stores.archive.searchQuery).toBe("");
        expect(document.activeElement).toBe(activeInput);
      });
    },
  );
});
