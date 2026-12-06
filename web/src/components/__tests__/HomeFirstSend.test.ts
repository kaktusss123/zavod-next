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

  it("supports project picker search, multi-select, manual paths, parent coverage, cancel/apply, and closes/ignores late responses on node switch", async () => {
    let resolveOldNodeProjects!: (value: { paths: string[] }) => void;
    const listKnownProjects = vi
      .fn()
      .mockResolvedValueOnce({
        paths: [
          "/Users/demo/repos/zavod-next",
          "/Users/demo/repos/zavod-next/subpkg",
          "/Users/demo/work/zavod-next",
          "/Users/demo/repos/fleet",
        ],
      })
      .mockImplementationOnce(
        () =>
          new Promise<{ paths: string[] }>((resolve) => {
            resolveOldNodeProjects = resolve;
          }),
      );

    const stores = createTestStores({ listKnownProjects });
    stores.shell.nodes = {
      ...stores.shell.nodes,
      "node-remote": {
        nodeId: "node-remote",
        name: "home-vm",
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

      const trigger = host.querySelector<HTMLButtonElement>('[data-testid="draft-projects"]')!;
      expect(trigger.textContent).toContain("Выбрать проект");

      // Open picker -> loads known projects and focuses search input
      trigger.click();
      await flushAll();
      const menu = document.body.querySelector<HTMLElement>('[data-testid="draft-projects-menu"]')!;
      expect(menu).not.toBeNull();
      const searchInput = menu.querySelector<HTMLInputElement>(
        'input[aria-label="Поиск проекта по имени или пути"]',
      )!;
      expect(document.activeElement).toBe(searchInput);

      // Select child and parent across search query changes -> selections persist
      const findPathBtn = (path: string) =>
        Array.from(menu.querySelectorAll<HTMLButtonElement>('[data-testid="projects-list"] button')).find(
          (b) => b.textContent?.includes(path),
        )!;

      findPathBtn("/Users/demo/repos/zavod-next/subpkg").click();
      await flushAll();
      searchInput.value = "fleet";
      searchInput.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      findPathBtn("/Users/demo/repos/fleet").click();
      await flushAll();

      // Clear search -> both selections survived query change
      searchInput.value = "";
      searchInput.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      findPathBtn("/Users/demo/repos/zavod-next").click();
      await flushAll();

      // Unsafe and Windows manual paths are rejected; valid ordinary absolute folder is added
      const manualInput = menu.querySelector<HTMLInputElement>(
        'input[aria-label="Путь к каталогу проекта"]',
      )!;
      for (const badPath of ["/tmp/../etc", "C:\\work\\app"]) {
        manualInput.value = badPath;
        manualInput.dispatchEvent(new Event("input", { bubbles: true }));
        manualInput.form!.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
        await flushAll();
        expect(menu.querySelector('[data-testid="project-path-error"]')).not.toBeNull();
      }

      manualInput.value = "/tmp/plain-folder";
      manualInput.dispatchEvent(new Event("input", { bubbles: true }));
      manualInput.form!.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
      await flushAll();
      expect(menu.querySelector('[data-testid="project-path-error"]')).toBeNull();

      // Parent covers subpkg: honest pre-apply notice explains only parent is sent
      const coveredNotice = menu.querySelector('[data-testid="projects-covered-notice"]');
      expect(coveredNotice?.textContent).toContain("только родитель");
      expect(coveredNotice?.textContent).toContain("символической ссылки");

      // 3 effective paths (+1 covered)
      const summaryBtn = menu.querySelector<HTMLButtonElement>('[data-testid="projects-footer-summary"]')!;
      expect(summaryBtn.textContent).toContain("Выбрано: 3");
      summaryBtn.click();
      await flushAll();
      const drawer = menu.querySelector<HTMLElement>('[data-testid="projects-selected-drawer"]')!;
      expect(drawer).not.toBeNull();
      // Remove fleet from expanded drawer
      drawer.querySelector<HTMLButtonElement>('button[aria-label="Убрать проект /Users/demo/repos/fleet"]')!.click();
      await flushAll();
      expect(summaryBtn.textContent).toContain("Выбрано: 2");

      // Apply commits effective paths without covered child
      Array.from(menu.querySelectorAll<HTMLButtonElement>("button"))
        .find((b) => b.textContent?.trim() === "Применить")!
        .click();
      await flushAll();
      expect(stores.firstSend.draft.projectPaths).toEqual([
        "/Users/demo/repos/zavod-next",
        "/tmp/plain-folder",
      ]);
      expect(document.activeElement).toBe(trigger);

      // Reopen preserves applied paths; cancel discards edits
      trigger.click();
      await flushAll();
      const reopened = document.body.querySelector<HTMLElement>('[data-testid="draft-projects-menu"]')!;
      expect(
        reopened.querySelector('[data-testid="projects-footer-summary"]')?.textContent,
      ).toContain("Выбрано: 2");
      reopened.querySelector<HTMLButtonElement>('[data-testid="projects-footer-summary"]')!.click();
      await flushAll();
      Array.from(reopened.querySelectorAll<HTMLButtonElement>("button"))
        .find((b) => b.textContent?.trim() === "Без проекта")!
        .click();
      await flushAll();
      Array.from(reopened.querySelectorAll<HTMLButtonElement>("button"))
        .find((b) => b.textContent?.trim() === "Отмена")!
        .click();
      await flushAll();
      expect(stores.firstSend.draft.projectPaths).toEqual([
        "/Users/demo/repos/zavod-next",
        "/tmp/plain-folder",
      ]);

      // Start an in-flight refresh on node-local, then switch to node-remote:
      // menu closes, paths clear, and late response for node-local is ignored
      trigger.click();
      await flushAll();
      const openBeforeSwitch = document.body.querySelector<HTMLElement>(
        '[data-testid="draft-projects-menu"]',
      )!;
      openBeforeSwitch
        .querySelector<HTMLButtonElement>('button[aria-label="Обновить список проектов"]')!
        .click();
      await flushAll();

      stores.firstSend.setNodeId("node-remote");
      await flushAll();
      expect(document.body.querySelector('[data-testid="draft-projects-menu"]')).toBeNull();
      expect(stores.firstSend.draft.projectPaths).toEqual([]);

      resolveOldNodeProjects({ paths: ["/stale/old-node-path"] });
      await flushAll();
      expect(stores.firstSend.knownProjectsByNode["node-local"]).not.toContain(
        "/stale/old-node-path",
      );
      expect(stores.firstSend.knownProjectsByNode["node-remote"]).toBeUndefined();
    } finally {
      unmount(component);
    }
  });

  it("handles never full-access, capability disappearance conflicts, session param rejection vs uncertainty, send button contrast, and single-row phone controls at 320px", async () => {
    const patchSession = vi
      .fn()
      .mockRejectedValueOnce(new ApiError(409, "conflict", "Конфликт версии параметров"))
      .mockRejectedValueOnce(new ApiError(0, "network_error", "Connection dropped"));

    const stores = createTestStores({ patchSession });
    stores.shell.nodes["node-local"] = {
      ...stores.shell.nodes["node-local"],
      capabilities: [
        {
          harness: "codex",
          models: [
            { id: "gpt-5.4", displayName: "GPT-5.4", thinkingLevels: ["low", "high"] },
          ],
          supportsThinking: true,
          supportsSteer: true,
          supportsNativeResume: false,
          supportsSubagents: true,
          dialogAnswerMode: "protocol_acked",
          permissionModes: ["on-request", "untrusted", "never"],
        },
      ],
    };
    const layout = new LayoutStore({ viewportWidth: 320, storage: null });
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();

      // Inactive send button uses dark muted contrast (not bright primary bg)
      const sendBtn = host.querySelector<HTMLButtonElement>('button[aria-label="Send message"]')!;
      expect(sendBtn.disabled).toBe(true);
      expect(sendBtn.className).toContain("bg-bg-active");
      expect(sendBtn.className).toContain("text-text-muted");

      // Default mode is on-request (never is NOT auto-selected); phone uses single-row 44x44 icon-only access button
      expect(stores.firstSend.draft.permissionMode).toBe("on-request");
      const controlsRow = host.querySelector<HTMLElement>('[data-testid="composer-controls-row"]')!;
      expect(controlsRow.className).toContain("flex-nowrap");
      const accessTrigger = host.querySelector<HTMLButtonElement>('[data-testid="composer-access"]')!;
      expect(accessTrigger.dataset.elevated).toBe("false");
      expect(accessTrigger.className).toContain("h-11");
      expect(accessTrigger.className).toContain("w-11");
      expect(accessTrigger.textContent?.trim()).toBe("");
      expect(accessTrigger.getAttribute("aria-label")).toContain("По запросу");

      // One-click selection of "never" activates warm elevated accent
      accessTrigger.click();
      await flushAll();
      const accessMenu = document.body.querySelector<HTMLElement>(
        '[data-testid="composer-access-menu"]',
      )!;
      const neverBtn = accessMenu.querySelector<HTMLButtonElement>(
        'button[data-permission-mode="never"]',
      )!;
      expect(neverBtn.dataset.elevated).toBe("true");
      neverBtn.click();
      await flushAll();
      expect(stores.firstSend.draft.permissionMode).toBe("never");
      expect(accessTrigger.dataset.elevated).toBe("true");

      // Capability disappearance keeps user choice intact and shows explicit conflict banner
      stores.shell.nodes = {
        ...stores.shell.nodes,
        "node-local": {
          ...stores.shell.nodes["node-local"],
          capabilities: [
            {
              ...stores.shell.nodes["node-local"].capabilities[0],
              models: [{ id: "gpt-5.2", displayName: "GPT-5.2", thinkingLevels: ["medium"] }],
              permissionModes: ["on-request"],
            },
          ],
        },
      };
      await flushAll();
      expect(stores.firstSend.draft.modelId).toBe("gpt-5.4");
      expect(stores.firstSend.draft.permissionMode).toBe("never");
      const conflictBanner = host.querySelector<HTMLElement>(
        '[data-testid="draft-capability-conflict"]',
      )!;
      expect(conflictBanner).not.toBeNull();
      expect(conflictBanner.textContent).toContain("gpt-5.4");
      expect(conflictBanner.textContent).toContain("never");

      // Phone 320px: projects picker opens as bottom sheet with 44px controls and returns focus on Esc
      const projectsTrigger = host.querySelector<HTMLButtonElement>('[data-testid="draft-projects"]')!;
      projectsTrigger.click();
      await flushAll();
      const phoneSheet = document.body.querySelector<HTMLElement>(
        '[data-testid="draft-projects-menu"]',
      )!;
      expect(phoneSheet.className).toContain("bottom-0");
      phoneSheet.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
      await flushAll();
      expect(document.body.querySelector('[data-testid="draft-projects-menu"]')).toBeNull();
      expect(document.activeElement).toBe(projectsTrigger);

      // Session mode: failed patch keeps active value and surfaces retryable error alert
      stores.shell.nodes = {
        ...stores.shell.nodes,
        "node-local": {
          ...stores.shell.nodes["node-local"],
          capabilities: [
            {
              ...stores.shell.nodes["node-local"].capabilities[0],
              permissionModes: ["on-request", "never"],
            },
          ],
        },
      };
      vi.spyOn(stores.ws, "send").mockReturnValue(true);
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
          session: makeSession({ id: "sess-1", permissionMode: "on-request" }),
          streams: [makeRootStream({ sessionId: "sess-1" })],
          events: [],
          queue: [],
          dialogs: [],
          projects: [],
          sandboxRestartRequired: false,
        },
      });
      await flushAll();

      host.querySelector<HTMLButtonElement>('[data-testid="composer-access"]')!.click();
      await flushAll();
      document.body
        .querySelector<HTMLButtonElement>('button[data-permission-mode="never"]')!
        .click();
      await flushAll();

      const paramErr = host.querySelector<HTMLElement>('[data-testid="session-param-error"]')!;
      expect(paramErr).not.toBeNull();
      expect(paramErr.dataset.uncertain).toBe("false");
      expect(paramErr.textContent).toContain("Конфликт версии параметров");
      expect(paramErr.textContent).toContain("В настройках: on-request");
      expect(paramErr.textContent).toContain("Выбрано: never (отклонено)");
      expect(paramErr.textContent).not.toContain("Действует:");
      expect(stores.session.session?.permissionMode).toBe("on-request");

      // Network drop during PATCH must report uncertain outcome without claiming rejection
      document.body
        .querySelector<HTMLButtonElement>('button[data-permission-mode="never"]')!
        .click();
      await flushAll();

      const uncertainErr = host.querySelector<HTMLElement>('[data-testid="session-param-error"]')!;
      expect(uncertainErr.dataset.uncertain).toBe("true");
      expect(uncertainErr.textContent).toContain("Результат сохранения неизвестен");
      expect(uncertainErr.textContent).toContain("В настройках: on-request");
      expect(uncertainErr.textContent).toContain("Выбрано: never (исход неизвестен)");
      expect(uncertainErr.textContent).not.toContain("не сохранено");
    } finally {
      unmount(component);
    }
  });
});
