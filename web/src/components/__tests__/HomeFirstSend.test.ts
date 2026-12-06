import { mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import App from "../../App.svelte";
import { ApiError } from "../../lib/api.js";
import { FIRST_SEND_RECOVERY_STORAGE_KEY } from "../../lib/firstSendRecoveryStorage.js";
import { LayoutStore } from "../../stores/layout.svelte.js";
import {
  createMemoryStorage,
  createTestStores,
  flushAll,
  makeRootStream,
  makeSession,
} from "./shellFixtures.js";

describe("Home first-send draft, single textarea continuity, and recovery UI", () => {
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

  it("opens home draft by default, preserves text/selection/title across navigation via ZAVOD, keeps sidebar filter, and never unmounts textarea", async () => {
    const stores = createTestStores();
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    stores.archive.selectedNodeFilter = "node-local";
    const layout = new LayoutStore({ viewportWidth: 1365, storage: null });
    layout.openRight();

    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();

      // Does not auto-select existing session; Details shows Russian hint
      expect(stores.session.activeSessionId).toBeNull();
      expect(
        host.querySelector('[data-testid="details-empty-state"]')?.textContent,
      ).toContain("Здесь появятся план, файлы и исполнители новой сессии.");
      // Single online node hides redundant node picker
      expect(host.querySelector('[data-testid="draft-node"]')).toBeNull();

      const textarea = host.querySelector<HTMLTextAreaElement>(
        'textarea[aria-label="Message to agent"]',
      )!;
      textarea.focus();
      textarea.value = "Draft message for selection check";
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
      textarea.setSelectionRange(6, 13);
      textarea.dispatchEvent(new Event("select", { bubbles: true }));

      // Optional title edited via header control
      host.querySelector<HTMLButtonElement>('[data-testid="draft-title"]')!.click();
      await flushAll();
      const titleInput = host.querySelector<HTMLInputElement>(
        'input[aria-label="Название новой сессии"]',
      )!;
      titleInput.value = "Мой черновик";
      titleInput.dispatchEvent(new Event("input", { bubbles: true }));
      titleInput.form!.dispatchEvent(
        new Event("submit", { bubbles: true, cancelable: true }),
      );
      await flushAll();
      expect(
        host.querySelector('[data-testid="new-session-title"]')?.textContent?.trim(),
      ).toBe("Мой черновик");

      // Navigate to existing session and deliver snapshot -> same physical textarea
      stores.session.open("node-local", "sess-1");
      await flushAll();
      stores.session.handleFrame({
        type: "session.snapshot",
        subId: stores.session.activeSubId!,
        nodeId: "node-local",
        sessionId: "sess-1",
        nodeEpoch: "epoch-1",
        seq: 1,
        state: {
          session: makeSession({ id: "sess-1" }),
          streams: [makeRootStream({ sessionId: "sess-1" })],
          events: [],
          queue: [],
          dialogs: [],
          projects: [],
          sandboxRestartRequired: false,
        },
      });
      await flushAll();
      expect(
        host.querySelector<HTMLTextAreaElement>('textarea[aria-label="Message to agent"]'),
      ).toBe(textarea);

      // Return via ZAVOD wordmark -> restores draft text, selection, title, and keeps sidebar filter
      host
        .querySelector<HTMLButtonElement>('[data-testid="sidebar-brand-home-btn"]')!
        .click();
      await flushAll();

      expect(stores.session.activeSessionId).toBeNull();
      expect(stores.archive.selectedNodeFilter).toBe("node-local");
      expect(
        host.querySelector<HTMLTextAreaElement>('textarea[aria-label="Message to agent"]'),
      ).toBe(textarea);
      expect(textarea.value).toBe("Draft message for selection check");
      expect(textarea.selectionStart).toBe(6);
      expect(textarea.selectionEnd).toBe(13);
      expect(
        host.querySelector('[data-testid="new-session-title"]')?.textContent?.trim(),
      ).toBe("Мой черновик");
    } finally {
      unmount(component);
    }
  });

  it("shows duplicate-name nodes with IDs and requires explicit file confirmation after switching target node", async () => {
    const stores = createTestStores();
    stores.shell.nodes = {
      ...stores.shell.nodes,
      "node-remote-2": {
        nodeId: "node-remote-2",
        name: "work-mac",
        role: "node",
        state: "online",
        supportsFirstSendRecovery: true,
        capabilities: stores.shell.nodes["node-local"].capabilities,
      },
    };
    const layout = new LayoutStore({ viewportWidth: 1365, storage: null });

    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();

      const nodeBtn = host.querySelector<HTMLButtonElement>('[data-testid="draft-node"]')!;
      expect(nodeBtn).not.toBeNull();
      expect(nodeBtn.textContent).toContain("work-mac (node-local)");

      stores.firstSend.setText("Keep text across node change");
      stores.firstSend.setProjectPaths(["/srv/old-project"]);
      stores.firstSend.addFiles([new File(["abc"], "spec.txt", { type: "text/plain" })]);
      await flushAll();

      // Switch to second node -> text kept, project paths cleared, file requires confirmation
      stores.firstSend.setNodeId("node-remote-2");
      await flushAll();

      expect(stores.firstSend.draft.text).toBe("Keep text across node change");
      expect(stores.firstSend.draft.projectPaths).toEqual([]);
      const fileRow = host.querySelector<HTMLElement>('[data-testid="draft-file-row"]')!;
      expect(fileRow.dataset.fileStatus).toBe("needs_node_confirmation");
      expect(
        host.querySelector<HTMLButtonElement>('button[aria-label="Send message"]')!.disabled,
      ).toBe(true);

      // Confirm file for new node -> send becomes enabled
      Array.from(fileRow.querySelectorAll<HTMLButtonElement>("button"))
        .find((b) => b.textContent?.includes("Подтвердить"))!
        .click();
      await flushAll();
      expect(fileRow.dataset.fileStatus).toBe("pending");
      expect(
        host.querySelector<HTMLButtonElement>('button[aria-label="Send message"]')!.disabled,
      ).toBe(false);
    } finally {
      unmount(component);
    }
  });

  it("blocks parallel second send on a partially created session card and completes after explicit reconcile", async () => {
    const created = makeSession({ id: "sess-partial", title: "Partial session" });
    const createSession = vi.fn(async (_nodeId, commandId) => ({
      commandId,
      created: true,
      session: created,
    }));
    const submitInput = vi
      .fn()
      .mockRejectedValueOnce(
        new ApiError(502, "peer_outcome_uncertain", "Tunnel dropped"),
      );
    const getInputReceipt = vi.fn(async (_nodeId, sessionId) => ({
      sessionId,
      deliveryAttemptId: "del-1",
      deliveryState: "delivered" as const,
    }));

    const stores = createTestStores({
      createSession,
      submitInput,
      getInputReceipt,
    });
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    const layout = new LayoutStore({ viewportWidth: 1365, storage: null });

    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();
      stores.firstSend.setText("First message");
      await flushAll();

      host
        .querySelector<HTMLButtonElement>('button[aria-label="Send message"]')!
        .click();
      await flushAll();

      // Partial success: session created, input uncertain -> attempt panel visible
      const attemptPanel = host.querySelector<HTMLElement>(
        '[data-testid="draft-attempt-panel"]',
      )!;
      expect(attemptPanel).not.toBeNull();
      expect(attemptPanel.textContent).toContain("sess-partial");

      // Opening the created session locks its composer against a parallel second first-send
      host
        .querySelector<HTMLButtonElement>('[data-testid="draft-open-created"]')!
        .click();
      await flushAll();
      stores.session.handleFrame({
        type: "session.snapshot",
        subId: stores.session.activeSubId!,
        nodeId: "node-local",
        sessionId: "sess-partial",
        nodeEpoch: "epoch-1",
        seq: 1,
        state: {
          session: created,
          streams: [makeRootStream({ sessionId: "sess-partial" })],
          events: [],
          queue: [],
          dialogs: [],
          projects: [],
          sandboxRestartRequired: false,
        },
      });
      await flushAll();

      const lockBanner = host.querySelector<HTMLElement>(
        '[data-testid="session-first-send-lock-banner"]',
      )!;
      expect(lockBanner).not.toBeNull();
      expect(
        host.querySelector<HTMLButtonElement>('button[aria-label="Send message"]')!.disabled,
      ).toBe(true);

      // Return to draft via banner and reconcile -> navigates cleanly to sess-partial
      lockBanner.querySelector<HTMLButtonElement>("button")!.click();
      await flushAll();
      host
        .querySelector<HTMLButtonElement>('[data-testid="draft-reconcile"]')!
        .click();
      await flushAll();

      expect(getInputReceipt).toHaveBeenCalledTimes(1);
      expect(stores.firstSend.attempt).toBeNull();
      expect(stores.session.activeSessionId).toBe("sess-partial");
    } finally {
      unmount(component);
    }
  });

  it("auto-reconciles read-only receipts once after reload without retrying writes", async () => {
    const storage = createMemoryStorage();
    storage.setItem(
      FIRST_SEND_RECOVERY_STORAGE_KEY,
      JSON.stringify({
        version: 1,
        nodeId: "node-local",
        supportsRecovery: true,
        createCommandId: "cmd-create-reload",
        sessionId: "sess-reloaded",
        uploads: [],
        inputCommandId: "cmd-input-reload",
        inputAccepted: false,
      }),
    );

    const getInputReceipt = vi.fn(async (_nodeId, sessionId) => ({
      sessionId,
      deliveryAttemptId: "del-reload",
      deliveryState: "delivered" as const,
    }));
    const createSession = vi.fn();
    const submitInput = vi.fn();

    const stores = createTestStores(
      { getInputReceipt, createSession, submitInput },
      storage,
    );
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    const layout = new LayoutStore({ viewportWidth: 1365, storage: null });

    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();
      expect(getInputReceipt).toHaveBeenCalledTimes(1);
      expect(createSession).not.toHaveBeenCalled();
      expect(submitInput).not.toHaveBeenCalled();
      expect(stores.session.activeSessionId).toBe("sess-reloaded");
    } finally {
      unmount(component);
    }
  });
});
