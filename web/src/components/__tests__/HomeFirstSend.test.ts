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
      expect(attemptPanel.textContent).toContain("Ответ на отправку сообщения не получен");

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

  it("requires explicit confirmation before abandoning recovery, hides file removal while input is frozen, and preserves newly typed text on reconcile", async () => {
    const storage = createMemoryStorage();
    storage.setItem(
      FIRST_SEND_RECOVERY_STORAGE_KEY,
      JSON.stringify({
        version: 1,
        nodeId: "node-local",
        supportsRecovery: true,
        createCommandId: "cmd-create-1",
        sessionId: "sess-reloaded",
        uploads: [{ attachmentId: "up-1", state: "uncertain" }],
        inputCommandId: "cmd-input-1",
        inputAccepted: false,
      }),
    );

    const getInputReceipt = vi
      .fn()
      .mockRejectedValueOnce(new ApiError(404, "not_found", "not yet"))
      .mockResolvedValueOnce({
        sessionId: "sess-reloaded",
        deliveryAttemptId: "del-1",
        deliveryState: "delivered" as const,
      });
    const getSessionUpload = vi
      .fn()
      .mockRejectedValueOnce(new ApiError(404, "not_found", "missing"));
    const submitInput = vi.fn();

    const stores = createTestStores(
      { getInputReceipt, getSessionUpload, submitInput },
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

      // Auto-reconcile got 404 -> recovery panel visible, file removal hidden while input is frozen
      const fileRow = host.querySelector<HTMLElement>('[data-testid="draft-file-row"]')!;
      expect(fileRow.dataset.fileStatus).toBe("uncertain");
      expect(fileRow.querySelector("button")).toBeNull();

      // Clicking "Начать заново" opens inline warning and does NOT drop attempt in one click
      host
        .querySelector<HTMLButtonElement>('[data-testid="draft-abandon-trigger"]')!
        .click();
      await flushAll();
      expect(host.querySelector('[data-testid="draft-abandon-confirm"]')).not.toBeNull();
      expect(stores.firstSend.attempt).not.toBeNull();

      // Cancel keeps attempt intact
      host
        .querySelector<HTMLButtonElement>('[data-testid="draft-abandon-cancel-btn"]')!
        .click();
      await flushAll();
      expect(host.querySelector('[data-testid="draft-abandon-confirm"]')).toBeNull();
      expect(stores.firstSend.attempt).not.toBeNull();

      // User types different text and clicks "Сверить" -> original delivered, local text preserved, no auto-send
      const textarea = host.querySelector<HTMLTextAreaElement>(
        'textarea[aria-label="Message to agent"]',
      )!;
      textarea.value = "Другой локальный текст";
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();

      host
        .querySelector<HTMLButtonElement>('[data-testid="draft-reconcile"]')!
        .click();
      await flushAll();

      expect(submitInput).not.toHaveBeenCalled();
      expect(stores.session.activeSessionId).toBeNull();
      expect(stores.firstSend.attempt).toBeNull();
      expect(textarea.value).toBe("Другой локальный текст");
      const notice = host.querySelector<HTMLElement>('[data-testid="draft-completed-notice"]')!;
      expect(notice).not.toBeNull();
      expect(notice.textContent).toContain("Набранный текст остался локально");
    } finally {
      unmount(component);
    }
  });

  it("ignores provisional WS-only nodes until REST confirms localNodeId, shows catalog errors, and never overrides explicit user selection", async () => {
    const localCaps = createTestStores().shell.nodes["node-local"].capabilities;
    const remoteNode = {
      nodeId: "node-remote",
      name: "remote-vm",
      role: "node" as const,
      state: "online" as const,
      nodeEpoch: "epoch-r1",
      supportsFirstSendRecovery: true,
      capabilities: localCaps,
    };
    const localNode = {
      nodeId: "node-local",
      name: "work-mac",
      role: "local" as const,
      state: "online" as const,
      nodeEpoch: "epoch-l1",
      supportsFirstSendRecovery: true,
      capabilities: localCaps,
    };

    let resolveNodes!: (value: { localNodeId: string; nodes: (typeof localNode | typeof remoteNode)[] }) => void;
    const listNodes = vi
      .fn()
      .mockRejectedValueOnce(new Error("Gateway timeout"))
      .mockImplementationOnce(
        () =>
          new Promise<{ localNodeId: string; nodes: (typeof localNode | typeof remoteNode)[] }>(
            (resolve) => {
              resolveNodes = resolve;
            },
          ),
      );

    const stores = createTestStores({ listNodes });
    stores.shell.localNodeId = null;
    stores.shell.catalogLoaded = false;
    stores.shell.nodes = {};
    stores.shell.sessionsByNode = {};
    stores.shell.nodeSummarySynced = {};
    vi.spyOn(stores.ws, "send").mockReturnValue(true);

    const layout = new LayoutStore({ viewportWidth: 1365, storage: null });
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();

      // Remote WS snapshot arrives before REST catalog -> must NOT auto-select or hide picker
      stores.shell.handleFrame({
        type: "shell.snapshot",
        nodeId: "node-remote",
        nodeEpoch: "epoch-r1",
        seq: 1,
        items: [],
      });
      await flushAll();

      expect(stores.firstSend.draft.nodeId).toBeNull();
      expect(host.querySelector('[data-testid="draft-node"]')).not.toBeNull();
      expect(
        host.querySelector<HTMLButtonElement>('button[aria-label="Send message"]')!.disabled,
      ).toBe(true);

      // Typed text and early file survive while waiting for REST
      const textarea = host.querySelector<HTMLTextAreaElement>(
        'textarea[aria-label="Message to agent"]',
      )!;
      textarea.value = "Typed during startup race";
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
      stores.firstSend.addFiles([new File(["data"], "early.txt", { type: "text/plain" })]);
      await flushAll();

      // Failed GET /api/nodes surfaces explicit error banner with retry and preserves text
      await stores.shell.loadNodes();
      await flushAll();
      expect(host.querySelector('[data-testid="draft-nodes-error"]')?.textContent).toContain(
        "Gateway timeout",
      );
      expect(stores.firstSend.draft.nodeId).toBeNull();
      expect(textarea.value).toBe("Typed during startup race");

      // Retry starts delayed loadNodes; resolving with full catalog picks localNodeId and flags early file
      host.querySelector<HTMLButtonElement>('[data-testid="draft-nodes-retry"]')!.click();
      await flushAll();
      expect(stores.firstSend.draft.nodeId).toBeNull();

      resolveNodes({ localNodeId: "node-local", nodes: [remoteNode, localNode] });
      await flushAll();

      expect(stores.firstSend.draft.nodeId).toBe("node-local");
      expect(textarea.value).toBe("Typed during startup race");
      expect(host.querySelector('[data-testid="draft-nodes-error"]')).toBeNull();
      const fileRow = host.querySelector<HTMLElement>('[data-testid="draft-file-row"]')!;
      expect(fileRow.dataset.fileStatus).toBe("needs_node_confirmation");
      expect(
        host.querySelector<HTMLButtonElement>('button[aria-label="Send message"]')!.disabled,
      ).toBe(true);
    } finally {
      unmount(component);
    }

    // Explicit user selection before delayed REST resolves must never be overwritten
    let resolveLateNodes!: (value: { localNodeId: string; nodes: (typeof localNode | typeof remoteNode)[] }) => void;
    const lateStores = createTestStores({
      listNodes: vi.fn(
        () =>
          new Promise<{ localNodeId: string; nodes: (typeof localNode | typeof remoteNode)[] }>(
            (resolve) => {
              resolveLateNodes = resolve;
            },
          ),
      ),
    });
    lateStores.shell.localNodeId = null;
    lateStores.shell.catalogLoaded = false;
    lateStores.shell.nodes = {};
    lateStores.shell.sessionsByNode = {};
    lateStores.shell.nodeSummarySynced = {};
    vi.spyOn(lateStores.ws, "send").mockReturnValue(true);

    const lateComponent = mount(App, {
      target: host,
      props: {
        stores: lateStores,
        layout: new LayoutStore({ viewportWidth: 1365, storage: null }),
        autoStart: false,
      },
    });

    try {
      await flushAll();
      lateStores.shell.handleFrame({
        type: "shell.snapshot",
        nodeId: "node-remote",
        nodeEpoch: "epoch-r1",
        seq: 1,
        items: [],
      });
      const pendingLoad = lateStores.shell.loadNodes();
      await flushAll();

      // User explicitly picks the provisional remote node before REST completes
      lateStores.firstSend.setNodeId("node-remote");
      await flushAll();

      resolveLateNodes({ localNodeId: "node-local", nodes: [localNode, remoteNode] });
      await pendingLoad;
      await flushAll();

      expect(lateStores.firstSend.draft.nodeId).toBe("node-remote");
      expect(lateStores.firstSend.draft.harness).toBe("codex");
    } finally {
      unmount(lateComponent);
    }
  });

  it("preserves last selected nodeId on the next clean form after success, including same-name replacement as unavailable and blocked", async () => {
    const created = makeSession({ id: "sess-remote-1", title: "Remote task" });
    const createSession = vi.fn(async (_nodeId, commandId) => ({
      commandId,
      created: true,
      session: created,
    }));
    const submitInput = vi.fn(async (_nodeId, _sessionId, commandId) => ({
      commandId,
      mode: "send" as const,
      accepted: true,
      replayed: false,
      deliveryAttemptId: "del-1",
      deliveryState: "delivered" as const,
    }));

    const stores = createTestStores({ createSession, submitInput });
    stores.shell.nodes = {
      ...stores.shell.nodes,
      "node-remote-old": {
        nodeId: "node-remote-old",
        name: "Build VM",
        role: "node",
        state: "online",
        nodeEpoch: "epoch-r1",
        supportsFirstSendRecovery: true,
        capabilities: [
          {
            ...stores.shell.nodes["node-local"].capabilities[0],
            permissionModes: ["on-request", "never"],
          },
        ],
      },
    };
    vi.spyOn(stores.ws, "send").mockReturnValue(true);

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
      stores.firstSend.setNodeId("node-remote-old");
      stores.firstSend.setProjectPaths(["/srv/build"]);
      stores.firstSend.setPermissionMode("never");
      stores.firstSend.setText("Ship it");
      await flushAll();

      host.querySelector<HTMLButtonElement>('button[aria-label="Send message"]')!.click();
      await flushAll();
      expect(stores.session.activeSessionId).toBe("sess-remote-1");

      // Remote node disappears and is replaced by a different ID with the same name
      const restNodes = { ...stores.shell.nodes };
      delete restNodes["node-remote-old"];
      stores.shell.nodes = {
        ...restNodes,
        "node-remote-new": {
          nodeId: "node-remote-new",
          name: "Build VM",
          role: "node",
          state: "online",
          nodeEpoch: "epoch-r2",
          supportsFirstSendRecovery: true,
          capabilities: stores.shell.nodes["node-local"].capabilities,
        },
      };
      await flushAll();

      // Next "+" opens clean form keeping the disappeared nodeId, blocked without silent switch
      host.querySelector<HTMLButtonElement>('[data-testid="sidebar-new-session-btn"]')!.click();
      await flushAll();

      expect(stores.session.activeSessionId).toBeNull();
      expect(stores.firstSend.draft.nodeId).toBe("node-remote-old");
      expect(stores.firstSend.draft.text).toBe("");
      expect(stores.firstSend.draft.projectPaths).toEqual([]);
      expect(stores.firstSend.draft.permissionMode).not.toBe("never");
      expect(stores.firstSend.files).toEqual([]);

      const nodeBtn = host.querySelector<HTMLButtonElement>('[data-testid="draft-node"]')!;
      expect(nodeBtn).not.toBeNull();
      expect(nodeBtn.textContent).toContain("Недоступна (node-remote-old)");
      expect(
        host.querySelector<HTMLButtonElement>('button[aria-label="Send message"]')!.disabled,
      ).toBe(true);
    } finally {
      unmount(component);
    }
  });
});
