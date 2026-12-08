import { flushSync, mount, tick, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import App from "../../../App.svelte";
import type { Session, SessionSummary } from "../../../gen/client.js";
import type { ZavodApi } from "../../../lib/api.js";
import type { AppStores } from "../../../stores/app.svelte.js";
import { UNDO_DURATION_MS } from "../../../stores/archive.svelte.js";
import { LayoutStore } from "../../../stores/layout.svelte.js";
import { createTestStores, makeSession } from "../../__tests__/shellFixtures.js";

function makeSummary(overrides: Partial<SessionSummary> = {}): SessionSummary {
  return {
    id: "sess-1",
    nodeId: "node-local",
    title: "Undo timer task",
    harness: "codex",
    status: "idle",
    queuePaused: false,
    hasUncertain: false,
    pendingDialogsCount: 0,
    queuedCount: 0,
    archive: { revision: 10, requiresConfirmation: false },
    createdAt: "2026-12-06T00:00:00Z",
    updatedAt: "2026-12-06T00:00:00Z",
    ...overrides,
  };
}

function archivedSession(
  id: string,
  archivedAt = "2026-12-06T01:00:00Z",
): Session {
  return makeSession({ id, archivedAt, archiveRevision: 11 });
}

function dispatchPointer(
  el: HTMLElement,
  type: "pointerenter" | "pointermove" | "pointerdown" | "pointerleave",
  pointerType = "mouse",
): void {
  const event = new MouseEvent(type, {
    bubbles: type === "pointermove" || type === "pointerdown",
  });
  Object.defineProperty(event, "pointerType", {
    configurable: true,
    value: pointerType,
  });
  el.dispatchEvent(event);
}

async function flushMicrotasks(): Promise<void> {
  flushSync();
  await tick();
  for (let i = 0; i < 4; i += 1) {
    await Promise.resolve();
  }
  flushSync();
}

interface MountedUndoApp {
  stores: AppStores;
  layout: LayoutStore;
  toastEl: HTMLElement;
  cleanup: () => void;
}

async function mountUndoApp(
  host: HTMLElement,
  options: {
    items?: SessionSummary[];
    patchSession?: ZavodApi["patchSession"];
  } = {},
): Promise<MountedUndoApp> {
  vi.useFakeTimers();
  const items = options.items ?? [makeSummary({ id: "sess-1" })];
  const firstId = items[0]!.id;
  const patchSession =
    options.patchSession ??
    vi
      .fn<ZavodApi["patchSession"]>()
      .mockResolvedValueOnce(archivedSession(firstId));

  const stores = createTestStores({ patchSession });
  vi.spyOn(stores.ws, "send").mockReturnValue(true);
  stores.shell.handleFrame({
    type: "shell.snapshot",
    nodeId: "node-local",
    nodeEpoch: "epoch-1",
    seq: 10,
    items,
  });

  const layout = new LayoutStore({ viewportWidth: 1365, storage: null });
  const component = mount(App, {
    target: host,
    props: { stores, layout, autoStart: false },
  });

  const cleanup = (): void => {
    unmount(component);
    stores.destroy();
  };

  try {
    flushSync();
    await stores.archive.requestArchive(
      stores.shell.getSessionSummary("node-local", firstId)!,
    );
    flushSync();

    const toastEl = host.querySelector<HTMLElement>(
      '[data-testid="sidebar-undo-slot"] [data-testid="archive-undo-toast"]',
    );
    if (!toastEl) {
      throw new Error("Expected initial UndoToast in sidebar-undo-slot");
    }
    return { stores, layout, toastEl, cleanup };
  } catch (err) {
    cleanup();
    throw err;
  }
}

describe("UndoToast lifecycle, replacement sync, and pointer handling", () => {
  let host: HTMLDivElement;

  beforeEach(() => {
    host = document.createElement("div");
    document.body.appendChild(host);
    window.history.replaceState(null, "", "/");
  });

  afterEach(() => {
    host.remove();
    vi.useRealTimers();
    vi.restoreAllMocks();
  });

  it("syncs hover and focus on in-place replacement without polling DOM on 50ms timer ticks", async () => {
    let resolveSecond!: (s: Session) => void;
    let resolveThird!: (s: Session) => void;
    const patchSession = vi
      .fn<ZavodApi["patchSession"]>()
      .mockResolvedValueOnce(archivedSession("sess-1"))
      .mockImplementationOnce(
        () => new Promise<Session>((r) => { resolveSecond = r; }),
      )
      .mockImplementationOnce(
        () => new Promise<Session>((r) => { resolveThird = r; }),
      );

    const app = await mountUndoApp(host, {
      patchSession,
      items: [
        makeSummary({ id: "sess-1", title: "First" }),
        makeSummary({ id: "sess-2", title: "Second" }),
        makeSummary({ id: "sess-3", title: "Third" }),
      ],
    });
    const { stores, toastEl } = app;

    try {
      let hovered = false;
      const matchesSpy = vi
        .spyOn(toastEl, "matches")
        .mockImplementation((selector) => selector === ":hover" && hovered);

      // Timer ticks must NOT re-query :hover
      vi.advanceTimersByTime(1000);
      flushSync();
      expect(matchesSpy).not.toHaveBeenCalled();
      expect(stores.archive.undoToast!.remainingMs).toBeLessThan(UNDO_DURATION_MS);

      // Hover with mouse before delayed second hide resolves
      hovered = true;
      dispatchPointer(toastEl, "pointerenter", "mouse");
      flushSync();
      expect(toastEl.dataset.paused).toBe("true");

      const firstId = stores.archive.undoToast!.id;
      const secondReq = stores.archive.requestArchive(
        stores.shell.getSessionSummary("node-local", "sess-2")!,
      );
      resolveSecond(archivedSession("sess-2", "2026-12-06T01:01:00Z"));
      await secondReq;
      flushSync();

      // Same DOM node, new toast.id: re-synced once, full duration preserved under hover
      expect(
        host.querySelector<HTMLElement>('[data-testid="archive-undo-toast"]'),
      ).toBe(toastEl);
      expect(stores.archive.undoToast!.id).not.toBe(firstId);
      expect(stores.archive.undoToast!.remainingMs).toBe(UNDO_DURATION_MS);
      expect(toastEl.dataset.paused).toBe("true");
      expect(matchesSpy).toHaveBeenCalledTimes(1);

      vi.advanceTimersByTime(1500);
      flushSync();
      expect(stores.archive.undoToast!.remainingMs).toBe(UNDO_DURATION_MS);

      // Focus survives replacement independently of hover
      const undoBtn = toastEl.querySelector<HTMLButtonElement>(
        '[data-testid="archive-undo-btn"]',
      )!;
      undoBtn.focus();
      hovered = false;
      dispatchPointer(toastEl, "pointerleave", "mouse");
      flushSync();
      expect(toastEl.dataset.paused).toBe("true");

      const thirdReq = stores.archive.requestArchive(
        stores.shell.getSessionSummary("node-local", "sess-3")!,
      );
      resolveThird(archivedSession("sess-3", "2026-12-06T01:02:00Z"));
      await thirdReq;
      flushSync();

      expect(stores.archive.undoToast!.remainingMs).toBe(UNDO_DURATION_MS);
      expect(toastEl.dataset.paused).toBe("true");
      vi.advanceTimersByTime(1000);
      flushSync();
      expect(stores.archive.undoToast!.remainingMs).toBe(UNDO_DURATION_MS);

      undoBtn.blur();
      flushSync();
      expect(toastEl.dataset.paused).toBe("false");
      vi.advanceTimersByTime(500);
      flushSync();
      expect(stores.archive.undoToast!.remainingMs).toBeLessThan(UNDO_DURATION_MS);
    } finally {
      app.cleanup();
    }
  });

  it("releases pause ownership on unmount without clearing a newer owner", async () => {
    const app = await mountUndoApp(host);
    const { stores, layout, toastEl: sidebarToast } = app;

    try {
      dispatchPointer(sidebarToast, "pointerenter", "mouse");
      flushSync();
      expect(stores.archive.undoToast!.paused).toBe(true);

      // Keep the collapsing pinned sidebar mounted until its close animation resolves
      // so the real sidebar and floating UndoToast instances briefly coexist.
      let resolveClose!: () => void;
      const closeFinished = new Promise<void>((resolve) => {
        resolveClose = resolve;
      });
      const pinnedLeft = host.querySelector<HTMLElement>(
        '[data-testid="pinned-left-pane"]',
      )!;
      Object.defineProperty(pinnedLeft, "getAnimations", {
        configurable: true,
        value: () => [{ finished: closeFinished }],
      });

      layout.closeLeft();
      await flushMicrotasks();

      expect(pinnedLeft.dataset.state).toBe("closing");
      expect(sidebarToast.isConnected).toBe(true);

      const floatingToast = host.querySelector<HTMLElement>(
        '[data-testid="center-pane"] [data-testid="archive-undo-toast"]',
      )!;
      expect(floatingToast).not.toBe(sidebarToast);

      // The real floating instance claims hover before the old sidebar instance unmounts.
      dispatchPointer(floatingToast, "pointerenter", "mouse");
      flushSync();
      expect(floatingToast.dataset.paused).toBe("true");

      // Completing panel close unmounts the old instance; its late release must not clear the new owner.
      resolveClose();
      await flushMicrotasks();
      expect(pinnedLeft.dataset.state).toBe("closed");
      expect(sidebarToast.isConnected).toBe(false);
      expect(host.querySelector('[data-testid="sidebar-undo-slot"]')).toBeNull();
      expect(floatingToast.dataset.paused).toBe("true");
      expect(stores.archive.undoToast!.paused).toBe(true);

      dispatchPointer(floatingToast, "pointerleave", "mouse");
      flushSync();
      expect(floatingToast.dataset.paused).toBe("false");

      // Unmounting a hovered toast with no newer owner releases the pause cleanly.
      dispatchPointer(floatingToast, "pointerenter", "mouse");
      flushSync();
      expect(floatingToast.dataset.paused).toBe("true");

      layout.openLeft();
      flushSync();
      expect(floatingToast.isConnected).toBe(false);
      expect(stores.archive.undoToast!.paused).toBe(false);
    } finally {
      app.cleanup();
    }
  });

  it("ignores touch pointers without sticky hover while still allowing mouse hover on hybrid devices", async () => {
    const patchSession = vi
      .fn<ZavodApi["patchSession"]>()
      .mockResolvedValueOnce(archivedSession("sess-1"))
      .mockResolvedValueOnce(archivedSession("sess-2", "2026-12-06T01:01:00Z"));

    const app = await mountUndoApp(host, {
      patchSession,
      items: [makeSummary({ id: "sess-1" }), makeSummary({ id: "sess-2" })],
    });
    const { stores, toastEl } = app;

    try {
      // Simulate sticky :hover left behind after a touch interaction
      vi.spyOn(toastEl, "matches").mockReturnValue(true);

      dispatchPointer(toastEl, "pointerenter", "touch");
      dispatchPointer(toastEl, "pointerdown", "touch");
      flushSync();
      expect(toastEl.dataset.paused).toBe("false");

      // Replacing the toast after touch must not stick pause via :hover
      await stores.archive.requestArchive(
        stores.shell.getSessionSummary("node-local", "sess-2")!,
      );
      flushSync();
      expect(toastEl.dataset.paused).toBe("false");

      // Subsequent mouse pointer on a hybrid device still pauses and resumes cleanly
      dispatchPointer(toastEl, "pointerenter", "mouse");
      flushSync();
      expect(toastEl.dataset.paused).toBe("true");

      dispatchPointer(toastEl, "pointerleave", "mouse");
      flushSync();
      expect(toastEl.dataset.paused).toBe("false");
    } finally {
      app.cleanup();
    }
  });
});
