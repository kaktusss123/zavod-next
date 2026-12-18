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
      expect(section.textContent).not.toContain("Последний ход со сведениями о запуске");
      expect(section.textContent).toContain("Глубина");
      expect(section.textContent).toContain("high");
      expect(section.textContent).toContain("medium");
      expect(section.textContent).toContain("Перезапустить процесс");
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

      // External saved-settings change matching launch closes stale modal and hides runtime section completely
      stores.session.session = {
        ...stores.session.session!,
        thinkingLevel: "medium",
      };
      await flushAll();
      expect(document.body.querySelector('[data-testid="apply-restart-modal"]')).toBeNull();
      expect(restartSession).not.toHaveBeenCalled();

      modelTrigger.click();
      await flushAll();
      expect(
        document.body.querySelector('[data-testid="session-runtime-settings-section"]'),
      ).toBeNull();
      modelTrigger.click();
      await flushAll();

      // Diverge again and confirm -> single restart call, no PATCH or input
      stores.session.session = {
        ...stores.session.session!,
        thinkingLevel: "low",
      };
      await flushAll();
      modelTrigger.click();
      await flushAll();
      document.body
        .querySelector<HTMLButtonElement>('[data-testid="composer-apply-restart-btn"]')!
        .click();
      await flushAll();

      const freshModal = document.body.querySelector<HTMLElement>(
        '[data-testid="apply-restart-modal"]',
      )!;
      expect(freshModal.textContent).toContain("low");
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

  it("hides runtime section when launch is absent, closes modal on session switch, and shows pending notice during active turn or pending PATCH", async () => {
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
    const launchDiffEvents = (sessionId: string) => [
      {
        seq: 1,
        sessionId,
        streamId: "stream-root",
        turnId: "turn-1",
        createdAt: "2026-12-06T00:00:00Z",
        payload: {
          kind: "turn" as const,
          status: "completed" as const,
          runtimeSettings: {
            scope: "thread" as const,
            launch: {
              harness: "codex",
              modelId: "qa-model",
              thinkingLevel: "medium",
            },
          },
        },
      },
    ];

    activateSession(stores, [], {
      id: "sess-no-launch",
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
      // No launch history -> runtime section renders nothing
      expect(
        document.body.querySelector('[data-testid="session-runtime-settings-section"]'),
      ).toBeNull();
      modelTrigger.click();
      await flushAll();

      // Session with launch divergence opens modal; switching active session closes modal without restarting
      activateSession(stores, launchDiffEvents("sess-legacy"), {
        id: "sess-legacy",
        status: "idle",
        modelId: "qa-model",
        thinkingLevel: "high",
      });
      await flushAll();
      modelTrigger.click();
      await flushAll();
      const applyBtn = document.body.querySelector<HTMLButtonElement>(
        '[data-testid="composer-apply-restart-btn"]',
      )!;
      expect(applyBtn).not.toBeNull();
      applyBtn.click();
      await flushAll();
      expect(document.body.querySelector('[data-testid="apply-restart-modal"]')).not.toBeNull();
      activateSession(stores, launchDiffEvents("sess-other"), {
        id: "sess-other",
        status: "running",
        modelId: "qa-model",
        thinkingLevel: "high",
      });
      await flushAll();
      expect(document.body.querySelector('[data-testid="apply-restart-modal"]')).toBeNull();
      expect(restartSession).not.toHaveBeenCalled();

      // Active turn replaces restart button with short pending status
      modelTrigger.click();
      await flushAll();
      expect(
        document.body.querySelector('[data-testid="composer-apply-restart-btn"]'),
      ).toBeNull();
      expect(
        document.body.querySelector('[data-testid="composer-apply-restart-pending"]')?.textContent?.trim(),
      ).toBe("Применится после перезапуска");

      // Idle session with pending local parameter PATCH also shows short pending status instead of restart button
      stores.shell.nodes["node-local"] = {
        ...stores.shell.nodes["node-local"],
        capabilities: [
          {
            ...defaultCapability,
            models: [{ id: "qa-model", displayName: "QA Model", thinkingLevels: ["medium", "high"] }],
          },
        ],
      };
      activateSession(stores, launchDiffEvents("sess-save"), {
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
        document.body.querySelector('[data-testid="composer-apply-restart-btn"]'),
      ).toBeNull();
      expect(
        document.body.querySelector('[data-testid="composer-apply-restart-pending"]')?.textContent?.trim(),
      ).toBe("Применится после перезапуска");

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

  it("hides restart footer for model/thinking/serviceTier changes on nodes supporting live turn settings, while keeping it for permissionMode divergence", async () => {
    const stores = createTestStores();
    stores.shell.nodes["node-local"] = {
      ...stores.shell.nodes["node-local"],
      supportsLiveTurnSettings: true,
      capabilities: [
        {
          ...stores.shell.nodes["node-local"].capabilities[0],
          models: [
            { id: "qa-model", displayName: "QA Model", thinkingLevels: ["medium", "high"] },
            { id: "next-model", displayName: "Next Model", thinkingLevels: ["medium", "high"] },
          ],
        },
      ],
    };

    activateSession(
      stores,
      [
        {
          seq: 1,
          sessionId: "sess-live",
          streamId: "stream-root",
          turnId: "turn-1",
          createdAt: "2026-12-06T00:00:00Z",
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
            },
          },
        },
      ],
      {
        id: "sess-live",
        status: "idle",
        modelId: "next-model",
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
      const modelTrigger = host.querySelector<HTMLButtonElement>('[data-testid="composer-model"]')!;
      modelTrigger.click();
      await flushAll();

      // Model & thinking changed on live-turn-settings node -> no restart prompt!
      expect(
        document.body.querySelector('[data-testid="session-runtime-settings-section"]'),
      ).toBeNull();

      // Permission mode diverges -> restart footer still appears for access mode only
      stores.session.session = {
        ...stores.session.session!,
        permissionMode: "full-access",
      };
      await flushAll();
      const section = document.body.querySelector<HTMLElement>(
        '[data-testid="session-runtime-settings-section"]',
      )!;
      expect(section).not.toBeNull();
      expect(section.textContent).toContain("Доступ");
      expect(section.textContent).not.toContain("Модель");
      expect(section.textContent).not.toContain("Глубина");
    } finally {
      unmount(component);
    }
  });
});
