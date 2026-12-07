import { mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import App from "../../App.svelte";
import type { Session } from "../../gen/client.js";
import type { ZavodApi } from "../../lib/api.js";
import { LayoutStore } from "../../stores/layout.svelte.js";
import {
  activateSession,
  createTestStores,
  flushAll,
} from "./shellFixtures.js";

describe("Session launch comparison and apply-by-restart confirmation", () => {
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

  it("shows launch comparison only in model menu, closes modal on external change, and restarts once without resending PATCH or input", async () => {
    const patchSession = vi.fn<ZavodApi["patchSession"]>();
    const submitInput = vi.fn<ZavodApi["submitInput"]>();
    const restartSession = vi.fn<ZavodApi["restartSession"]>().mockResolvedValue({ ok: true });
    const stores = createTestStores({ patchSession, submitInput, restartSession });
    stores.shell.nodes["node-local"] = {
      ...stores.shell.nodes["node-local"],
      capabilities: [
        {
          ...stores.shell.nodes["node-local"].capabilities[0],
          models: [
            { id: "qa-model", displayName: "QA Model", thinkingLevels: ["medium", "high"] },
          ],
        },
      ],
    };

    activateSession(
      stores,
      [
        {
          seq: 1,
          sessionId: "sess-1",
          streamId: "stream-root",
          turnId: "turn-1",
          createdAt: "2026-12-06T00:00:00Z",
          payload: { kind: "message", role: "user", text: "First turn" },
        },
        {
          seq: 2,
          sessionId: "sess-1",
          streamId: "stream-root",
          turnId: "turn-1",
          createdAt: "2026-12-06T00:00:05Z",
          payload: {
            kind: "turn",
            status: "completed",
            runtimeSettings: {
              scope: "thread",
              launch: {
                harness: "codex",
                modelId: "qa-model",
                thinkingLevel: "medium",
                permissionMode: "workspace-write",
              },
              sent: {
                harness: "codex",
                modelId: "qa-model",
                thinkingLevel: "medium",
              },
              observed: {
                harness: "codex",
                modelId: "reported-by-thread",
                thinkingLevel: "low",
              },
            },
          },
        },
      ],
      {
        id: "sess-1",
        status: "idle",
        queuePaused: true,
        modelId: "qa-model",
        thinkingLevel: "high",
        permissionMode: "workspace-write",
      },
    );

    const component = mount(App, {
      target: host,
      props: {
        stores,
        layout: new LayoutStore({ viewportWidth: 1365, storage: null }),
        autoStart: false,
      },
    });

    try {
      await flushAll();

      // Access menu stays focused on access choice and does not duplicate runtime settings section
      host.querySelector<HTMLButtonElement>('[data-testid="composer-access"]')!.click();
      await flushAll();
      expect(
        document.body.querySelector('[data-testid="session-runtime-settings-section"]'),
      ).toBeNull();

      // Model menu shows launch comparison without false model divergence from thread observation
      const modelTrigger = host.querySelector<HTMLButtonElement>('[data-testid="composer-model"]')!;
      modelTrigger.click();
      await flushAll();

      const section = document.body.querySelector<HTMLElement>(
        '[data-testid="session-runtime-settings-section"]',
      )!;
      expect(section).not.toBeNull();
      expect(section.textContent).toContain("Последний ход со сведениями о запуске");
      expect(section.textContent).toContain("Глубина");
      expect(section.textContent).toContain("high");
      expect(section.textContent).toContain("medium");
      expect(section.textContent).not.toContain("reported-by-thread");
      expect(section.textContent).not.toContain("Модель");

      // Open confirmation modal, verify exact saved values & warnings
      section.querySelector<HTMLButtonElement>('[data-testid="composer-apply-restart-btn"]')!.click();
      await flushAll();

      const modal = document.body.querySelector<HTMLElement>('[data-testid="apply-restart-modal"]')!;
      expect(modal).not.toBeNull();
      expect(modal.textContent).toContain("qa-model");
      expect(modal.textContent).toContain("high");
      expect(modal.textContent).toContain("на момент обработки запроса");
      expect(modal.textContent).toContain("Пауза очереди сохранится");

      // External saved-settings change closes the stale modal automatically
      stores.session.session = {
        ...stores.session.session!,
        thinkingLevel: "medium",
      };
      await flushAll();
      expect(document.body.querySelector('[data-testid="apply-restart-modal"]')).toBeNull();
      expect(restartSession).not.toHaveBeenCalled();

      // Re-open with fresh saved values and confirm -> single restart call, no PATCH or input
      modelTrigger.click();
      await flushAll();
      document.body
        .querySelector<HTMLButtonElement>('[data-testid="composer-apply-restart-btn"]')!
        .click();
      await flushAll();

      const freshModal = document.body.querySelector<HTMLElement>(
        '[data-testid="apply-restart-modal"]',
      )!;
      expect(freshModal.textContent).toContain("medium");
      freshModal
        .querySelector<HTMLButtonElement>('[data-testid="apply-restart-confirm-btn"]')!
        .click();
      await flushAll();

      expect(restartSession).toHaveBeenCalledTimes(1);
      expect(restartSession).toHaveBeenCalledWith("node-local", "sess-1");
      expect(patchSession).not.toHaveBeenCalled();
      expect(submitInput).not.toHaveBeenCalled();
    } finally {
      unmount(component);
    }
  });

  it("blocks apply-restart during pending parameter save, active turn, or address switch, and allows action without capabilities", async () => {
    let resolvePatch!: (session: Session) => void;
    const pendingPatch = new Promise<Session>((resolve) => {
      resolvePatch = resolve;
    });
    const patchSession = vi
      .fn<ZavodApi["patchSession"]>()
      .mockReturnValueOnce(pendingPatch);
    const restartSession = vi.fn<ZavodApi["restartSession"]>().mockResolvedValue({ ok: true });
    const stores = createTestStores({ patchSession, restartSession });
    const defaultCapability = stores.shell.nodes["node-local"].capabilities[0];
    stores.shell.nodes["node-local"] = {
      ...stores.shell.nodes["node-local"],
      capabilities: [],
    };
    activateSession(stores, [], {
      id: "sess-legacy",
      status: "idle",
      modelId: "custom/model-v1",
      thinkingLevel: "high",
    });

    const component = mount(App, {
      target: host,
      props: {
        stores,
        layout: new LayoutStore({ viewportWidth: 390, storage: null }),
        autoStart: false,
      },
    });

    try {
      await flushAll();
      const modelTrigger = host.querySelector<HTMLButtonElement>('[data-testid="composer-model"]')!;
      expect(modelTrigger.disabled).toBe(false);
      modelTrigger.click();
      await flushAll();

      const applyBtn = document.body.querySelector<HTMLButtonElement>(
        '[data-testid="composer-apply-restart-btn"]',
      )!;
      expect(applyBtn.disabled).toBe(false);

      // Open modal, then switch active session -> modal closes and restart is never called
      applyBtn.click();
      await flushAll();
      expect(document.body.querySelector('[data-testid="apply-restart-modal"]')).not.toBeNull();
      activateSession(stores, [], { id: "sess-other", status: "running" });
      await flushAll();
      expect(document.body.querySelector('[data-testid="apply-restart-modal"]')).toBeNull();
      expect(restartSession).not.toHaveBeenCalled();

      // Active turn disables apply-restart in model menu
      modelTrigger.click();
      await flushAll();
      expect(
        document.body.querySelector<HTMLButtonElement>('[data-testid="composer-apply-restart-btn"]')
          ?.disabled,
      ).toBe(true);

      // Idle session with pending local parameter PATCH also disables apply-restart
      stores.shell.nodes["node-local"] = {
        ...stores.shell.nodes["node-local"],
        capabilities: [
          {
            ...defaultCapability,
            models: [{ id: "qa-model", displayName: "QA Model", thinkingLevels: ["medium", "high"] }],
          },
        ],
      };
      activateSession(stores, [], {
        id: "sess-save",
        status: "idle",
        modelId: "qa-model",
        thinkingLevel: "high",
      });
      await flushAll();

      const patchPromise = stores.composer.sessionParams.patch(
        stores.session,
        { nodeId: "node-local", sessionId: "sess-save" },
        "thinkingLevel",
        "medium",
        {
          canWrite: true,
          capabilities: stores.shell.nodes["node-local"].capabilities[0],
          currentModelId: "qa-model",
        },
      );
      await flushAll();

      modelTrigger.click();
      await flushAll();
      expect(
        document.body.querySelector<HTMLButtonElement>('[data-testid="composer-apply-restart-btn"]')
          ?.disabled,
      ).toBe(true);

      expect(patchSession).toHaveBeenCalledTimes(1);
      resolvePatch({
        ...stores.session.session!,
        thinkingLevel: "medium",
      });
      await patchPromise;
    } finally {
      unmount(component);
    }
  });
});
