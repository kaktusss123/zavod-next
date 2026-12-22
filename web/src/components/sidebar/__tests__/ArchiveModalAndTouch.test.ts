import { mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import App from "../../../App.svelte";
import type { SessionSummary } from "../../../gen/client.js";
import type { ZavodApi } from "../../../lib/api.js";
import { LayoutStore } from "../../../stores/layout.svelte.js";
import {
  activateSession,
  createTestStores,
  flushAll,
  makeSession,
} from "../../__tests__/shellFixtures.js";

function makeRect(top: number, bottom: number, left = 8, right = 312): DOMRect {
  return {
    x: left,
    y: top,
    top,
    bottom,
    left,
    right,
    width: right - left,
    height: bottom - top,
    toJSON: () => ({}),
  };
}

function makeSummary(overrides: Partial<SessionSummary> = {}): SessionSummary {
  return {
    id: "sess-1",
    nodeId: "node-local",
    title: "Long_unbreakable_task_title_for_320x355_viewport_regression_check_0123456789",
    harness: "codex",
    status: "idle",
    queuePaused: true,
    hasUncertain: true,
    pendingDialogsCount: 0,
    queuedCount: 2,
    archivedAt: "2026-12-06T01:00:00Z",
    archive: { revision: 10, requiresConfirmation: true },
    projectCount: 1,
    firstProjectName: "zavod",
    createdAt: "2026-12-06T00:00:00Z",
    updatedAt: "2026-12-06T00:00:00Z",
    ...overrides,
  };
}

describe("Archive confirm modal, mobile drawer, and keyboard focus regressions", () => {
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

  function mountArchiveApp(
    items: SessionSummary[],
    viewportWidth: number,
    patchSession?: ZavodApi["patchSession"],
  ) {
    const stores = createTestStores(patchSession ? { patchSession } : undefined);
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    stores.shell.handleFrame({
      type: "shell.snapshot",
      nodeId: "node-local",
      nodeEpoch: "epoch-1",
      seq: 10,
      items,
    });
    const layout = new LayoutStore({ viewportWidth, storage: null });
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });
    return { stores, layout, component };
  }

  it("preserves mobile drawer and focus on modal cancel, surfaces conflict alert above title, rescues disabled submit focus, and shows concise undo toast", async () => {
    const patchSession = vi
      .fn<ZavodApi["patchSession"]>()
      .mockResolvedValueOnce(makeSession({ id: "sess-1", archiveRevision: 11 }))
      .mockResolvedValueOnce(makeSession({ id: "sess-2", archiveRevision: 11 }));

    const { stores, component } = mountArchiveApp(
      [
        makeSummary({ id: "sess-1" }),
        makeSummary({
          id: "sess-2",
          title: "Simple archived task",
          queuePaused: false,
          hasUncertain: false,
          queuedCount: 0,
          archive: { revision: 10, requiresConfirmation: false },
        }),
      ],
      320,
      patchSession,
    );

    try {
      await flushAll();
      host
        .querySelector<HTMLButtonElement>('[data-testid="sidebar-open-btn"]')!
        .click();
      await flushAll();

      const drawer = document.body.querySelector<HTMLElement>(
        '[data-testid="left-drawer"]',
      )!;
      drawer
        .querySelector<HTMLButtonElement>('[data-testid="archive-group-toggle"]')!
        .click();
      await flushAll();

      drawer
        .querySelector<HTMLButtonElement>(
          '[data-testid="session-restore-btn-node-local-sess-1"]',
        )!
        .click();
      await flushAll();

      stores.shell.handleFrame({
        type: "shell.delta",
        nodeId: "node-local",
        nodeEpoch: "epoch-1",
        seq: 11,
        removedIds: [],
        upserts: [
          makeSummary({
            id: "sess-1",
            archivedAt: undefined,
            archive: { revision: 11, requiresConfirmation: true },
          }),
        ],
      });
      await flushAll();

      // Restoring from archive on phone closes the drawer and selects sess-1; reopen drawer to exercise modal-over-drawer Undo flow
      expect(stores.session.activeSessionId).toBe("sess-1");
      host.querySelector<HTMLButtonElement>('[data-testid="sidebar-open-btn"]')!.click();
      await flushAll();
      const reopenedDrawer = document.body.querySelector<HTMLElement>(
        '[data-testid="left-drawer"]',
      )!;

      // Undo opens confirmation modal above mobile drawer
      const undoBtn = reopenedDrawer.querySelector<HTMLButtonElement>(
        '[data-testid="archive-undo-btn"]',
      )!;
      undoBtn.focus();
      undoBtn.click();
      await flushAll();

      const modal = document.body.querySelector<HTMLElement>(
        '[data-testid="archive-confirm-modal"]',
      )!;
      expect(modal.textContent).toContain("Вернуть задачу в архив?");
      expect(modal.textContent).toContain("Очередь на паузе");
      expect(modal.textContent).toContain("неопределённый статус доставки");

      // Cancel closes only the modal, keeps drawer open, and returns focus inside drawer without tooltip
      modal
        .querySelector<HTMLButtonElement>('[data-testid="archive-confirm-cancel-btn"]')!
        .click();
      await flushAll();
      expect(
        document.body.querySelector('[data-testid="archive-confirm-modal"]'),
      ).toBeNull();
      expect(
        document.body.querySelector('[data-testid="left-drawer"]'),
      ).not.toBeNull();
      expect(reopenedDrawer.contains(document.activeElement)).toBe(true);
      expect(document.body.querySelector('[role="tooltip"]')).toBeNull();
      expect(patchSession).toHaveBeenCalledTimes(1);

      // The phone archive occupies the drawer. Return to the restored card.
      drawer.querySelector<HTMLButtonElement>('[data-testid="archive-group-toggle"]')!.click();
      await flushAll();

      // Reopen via card archive button: conflict places alert above title, resets scroll without hijacking Cancel focus
      reopenedDrawer
        .querySelector<HTMLButtonElement>(
          '[data-testid="session-archive-btn-node-local-sess-1"]',
        )!
        .click();
      await flushAll();

      const modal2 = document.body.querySelector<HTMLElement>(
        '[data-testid="archive-confirm-modal"]',
      )!;
      const body2 = modal2.querySelector<HTMLDivElement>(
        '[data-testid="archive-confirm-body"]',
      )!;
      const cancelBtn2 = modal2.querySelector<HTMLButtonElement>(
        '[data-testid="archive-confirm-cancel-btn"]',
      )!;
      const submitBtn2 = modal2.querySelector<HTMLButtonElement>(
        '[data-testid="archive-confirm-submit-btn"]',
      )!;
      body2.scrollTop = 180;
      cancelBtn2.focus();

      stores.shell.handleFrame({
        type: "shell.delta",
        nodeId: "node-local",
        nodeEpoch: "epoch-1",
        seq: 12,
        removedIds: [],
        upserts: [
          makeSummary({
            id: "sess-1",
            archivedAt: undefined,
            archive: { revision: 12, requiresConfirmation: true },
          }),
        ],
      });
      await flushAll();

      const alert = modal2.querySelector<HTMLElement>(
        '[data-testid="archive-confirm-stale-alert"]',
      )!;
      const titleEl = modal2.querySelector<HTMLElement>(
        '[data-testid="archive-confirm-session-title"]',
      )!;
      expect(alert).not.toBeNull();
      expect(
        Boolean(
          alert.compareDocumentPosition(titleEl) &
            Node.DOCUMENT_POSITION_FOLLOWING,
        ),
      ).toBe(true);
      expect(body2.scrollTop).toBe(0);
      expect(submitBtn2.disabled).toBe(true);
      expect(document.activeElement).toBe(cancelBtn2);

      // Short 320x185 viewport: when scrolling back to the conflict alert disables Submit or pushes focused Cancel below the panel, rescue focus to the visible top Close button
      cancelBtn2.click();
      await flushAll();
      for (const [initialFocus, seq] of [["submit", 13], ["cancel", 14]] as const) {
        await stores.archive.requestArchive(
          stores.shell.getSessionSummary("node-local", "sess-1")!,
        );
        await flushAll();
        const shortModal = document.body.querySelector<HTMLElement>(
          '[data-testid="archive-confirm-modal"]',
        )!;
        const closeBtn = shortModal.querySelector<HTMLButtonElement>(
          '[data-testid="archive-confirm-close-btn"]',
        )!;
        const cancelBtn = shortModal.querySelector<HTMLButtonElement>(
          '[data-testid="archive-confirm-cancel-btn"]',
        )!;
        const submitBtn = shortModal.querySelector<HTMLButtonElement>(
          '[data-testid="archive-confirm-submit-btn"]',
        )!;
        vi.spyOn(shortModal, "getBoundingClientRect").mockReturnValue(makeRect(8, 177));
        vi.spyOn(closeBtn, "getBoundingClientRect").mockReturnValue(makeRect(16, 60, 260, 304));
        vi.spyOn(cancelBtn, "getBoundingClientRect").mockReturnValue(makeRect(270, 314, 100, 180));
        shortModal.scrollTop = 140;
        (initialFocus === "submit" ? submitBtn : cancelBtn).focus();
        stores.shell.handleFrame({
          type: "shell.delta",
          nodeId: "node-local",
          nodeEpoch: "epoch-1",
          seq,
          removedIds: [],
          upserts: [
            makeSummary({
              id: "sess-1",
              archivedAt: undefined,
              archive: { revision: seq, requiresConfirmation: true },
            }),
          ],
        });
        await flushAll();
        expect(shortModal.scrollTop).toBe(0);
        expect(submitBtn.disabled).toBe(true);
        expect(document.activeElement).toBe(closeBtn);
        expect(closeBtn.className).toContain("h-11");
        expect(closeBtn.className).toContain("w-11");
        expect(closeBtn.className).not.toContain("-mt-");
        expect(closeBtn.className).not.toContain("-mr-");
        closeBtn.click();
        await flushAll();
      }

      // Restore sess-2 -> UndoToast shows concise summary
      await stores.archive.requestRestore(
        stores.shell.getSessionSummary("node-local", "sess-2")!,
      );
      await flushAll();
      const summaryEl = reopenedDrawer.querySelector<HTMLElement>(
        '[data-testid="archive-undo-summary"]',
      )!;
      expect(summaryEl.textContent?.trim()).toBe("В списке");
    } finally {
      unmount(component);
    }
  });

  it("keeps focus on a stable target across restoring the last archived card, confirmed undo-of-restore, direct undo, late focus moves, and resize", async () => {
    let resolveLastRestore!: (s: ReturnType<typeof makeSession>) => void;
    let resolveDirectUndo!: (s: ReturnType<typeof makeSession>) => void;
    const patchSession = vi
      .fn<ZavodApi["patchSession"]>()
      .mockImplementationOnce(
        () => new Promise((r) => { resolveLastRestore = r; }),
      )
      .mockResolvedValueOnce(
        makeSession({
          id: "sess-1",
          archivedAt: "2026-12-06T03:00:00Z",
          archiveRevision: 12,
        }),
      )
      .mockResolvedValueOnce(
        makeSession({
          id: "sess-2",
          archivedAt: "2026-12-06T03:10:00Z",
          archiveRevision: 11,
        }),
      )
      .mockImplementationOnce(
        () => new Promise((r) => { resolveDirectUndo = r; }),
      );

    const { stores, layout, component } = mountArchiveApp(
      [
        makeSummary({
          id: "sess-1",
          title: "Last archived task",
          archivedAt: "2026-12-06T01:00:00Z",
          queuePaused: true,
          hasUncertain: false,
          queuedCount: 1,
          archive: { revision: 10, requiresConfirmation: true },
          updatedAt: "2026-12-06T02:00:00Z",
        }),
        makeSummary({
          id: "sess-2",
          title: "Neighbor active task",
          archivedAt: undefined,
          queuePaused: false,
          hasUncertain: false,
          queuedCount: 0,
          archive: { revision: 10, requiresConfirmation: false },
          updatedAt: "2026-12-06T01:00:00Z",
        }),
      ],
      1365,
      patchSession,
    );
    activateSession(stores, [], { id: "sess-2", title: "Neighbor active task" });

    try {
      await flushAll();

      // 1. Direct keyboard restore of the LAST archived card must not focus the soon-to-unmount archive toggle or drop to BODY
      host
        .querySelector<HTMLButtonElement>('[data-testid="archive-group-toggle"]')!
        .click();
      await flushAll();
      const restoreBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="session-restore-btn-node-local-sess-1"]',
      )!;
      restoreBtn.focus();
      restoreBtn.click();
      await flushAll();

      const collapseBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="sidebar-collapse-btn"]',
      )!;
      expect(document.activeElement).toBe(collapseBtn);

      resolveLastRestore(
        makeSession({ id: "sess-1", archivedAt: undefined, archiveRevision: 11 }),
      );
      stores.shell.handleFrame({
        type: "shell.delta",
        nodeId: "node-local",
        nodeEpoch: "epoch-1",
        seq: 11,
        removedIds: [],
        upserts: [
          makeSummary({
            id: "sess-1",
            title: "Last archived task",
            archivedAt: undefined,
            queuePaused: true,
            hasUncertain: false,
            queuedCount: 1,
            archive: { revision: 11, requiresConfirmation: true },
            updatedAt: "2026-12-06T02:00:00Z",
          }),
        ],
      });
      await flushAll();
      expect(host.querySelector('[data-testid="archive-section"]')).toBeNull();
      expect(document.activeElement).toBe(collapseBtn);

      // 2. Confirmed undo-of-restore archives active sess-1 and advances away to home composer (never dying sess-1 or BODY)
      const undoBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="archive-undo-btn"]',
      )!;
      undoBtn.focus();
      undoBtn.click();
      await flushAll();
      const submitBtn = document.body.querySelector<HTMLButtonElement>(
        '[data-testid="archive-confirm-submit-btn"]',
      )!;
      submitBtn.focus();
      submitBtn.click();
      await flushAll();

      const composerTa = host.querySelector<HTMLTextAreaElement>(
        '[data-testid="composer-region"] textarea',
      )!;
      expect(stores.session.activeSessionId).toBeNull();
      expect(document.activeElement).toBe(composerTa);

      stores.shell.handleFrame({
        type: "shell.delta",
        nodeId: "node-local",
        nodeEpoch: "epoch-1",
        seq: 12,
        removedIds: [],
        upserts: [
          makeSummary({
            id: "sess-1",
            title: "Last archived task",
            archivedAt: "2026-12-06T03:00:00Z",
            queuePaused: true,
            hasUncertain: false,
            queuedCount: 1,
            archive: { revision: 12, requiresConfirmation: true },
            updatedAt: "2026-12-06T02:00:00Z",
          }),
        ],
      });
      await flushAll();
      expect(document.activeElement).toBe(composerTa);

      // 3. Direct undo recovers focus off disabled button & respects late focus move to composer
      await stores.archive.requestArchive(
        stores.shell.getSessionSummary("node-local", "sess-2")!,
      );
      await flushAll();
      const directUndoBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="archive-undo-btn"]',
      )!;
      directUndoBtn.focus();
      directUndoBtn.click();
      await flushAll();
      expect(document.activeElement).toBe(collapseBtn);

      const composer = host.querySelector<HTMLTextAreaElement>(
        'textarea[aria-label="Message to agent"]',
      )!;
      composer.focus();
      resolveDirectUndo(
        makeSession({ id: "sess-2", archivedAt: undefined, archiveRevision: 12 }),
      );
      await flushAll();
      expect(document.activeElement).toBe(composer);

      // 4. Cancel modal after breakpoint resize 1365 -> 390 returns focus to visible sidebar-open-btn
      stores.shell.handleFrame({
        type: "shell.delta",
        nodeId: "node-local",
        nodeEpoch: "epoch-1",
        seq: 13,
        removedIds: [],
        upserts: [
          makeSummary({
            id: "sess-2",
            title: "Neighbor active task",
            archivedAt: undefined,
            queuePaused: true,
            hasUncertain: false,
            queuedCount: 1,
            archive: { revision: 12, requiresConfirmation: true },
          }),
        ],
      });
      await flushAll();
      const sess2ArchiveBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="session-archive-btn-node-local-sess-2"]',
      )!;
      sess2ArchiveBtn.focus();
      sess2ArchiveBtn.click();
      await flushAll();

      layout.setViewportWidth(390);
      await flushAll();
      document.body
        .querySelector<HTMLButtonElement>('[data-testid="archive-confirm-cancel-btn"]')!
        .click();
      await flushAll();
      expect(document.activeElement).toBe(
        host.querySelector<HTMLButtonElement>('[data-testid="sidebar-open-btn"]'),
      );
    } finally {
      unmount(component);
    }
  });
});
