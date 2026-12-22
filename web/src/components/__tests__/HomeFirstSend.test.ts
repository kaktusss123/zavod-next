import { mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import App from "../../App.svelte";
import type { Capabilities, NodeInfo, Session } from "../../gen/client.js";
import { ApiError, type ZavodApi } from "../../lib/api.js";
import type { AppStores } from "../../stores/app.svelte.js";
import {
  FIRST_SEND_DRAFT_STORAGE_KEY,
  FirstSendStore,
} from "../../stores/firstSend.svelte.js";
import { LayoutStore } from "../../stores/layout.svelte.js";
import { installReadingGeometryMock } from "./readingGeometryMock.js";
import {
  createTestStores,
  flushAll,
  makeRootStream,
  makeSession,
} from "./shellFixtures.js";

function makeRemoteNode(
  baseNode: NodeInfo,
  nodeId: string,
  name: string,
  overrides: Partial<NodeInfo> = {},
  capOverrides?: Partial<Capabilities>,
): NodeInfo {
  return {
    nodeId,
    name,
    role: "node",
    state: "online",
    nodeEpoch: "epoch-r1",
    supportsCommandIntake: true,
    capabilities: [
      {
        ...baseNode.capabilities[0],
        ...capOverrides,
      },
    ],
    ...overrides,
  };
}

function setInputValue(
  el: HTMLInputElement | HTMLTextAreaElement,
  value: string,
): void {
  el.value = value;
  el.dispatchEvent(new Event("input", { bubbles: true }));
}

function submitForm(input: HTMLInputElement): void {
  input.form!.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
}

function findButtonByText(
  root: ParentNode,
  text: string,
  exact = true,
): HTMLButtonElement {
  return Array.from(root.querySelectorAll<HTMLButtonElement>("button")).find((b) =>
    exact ? b.textContent?.trim() === text : b.textContent?.includes(text),
  )!;
}

function textareaEl(host: HTMLElement): HTMLTextAreaElement {
  return host.querySelector<HTMLTextAreaElement>('textarea[aria-label="Message to agent"]')!;
}

function sendButton(host: HTMLElement): HTMLButtonElement {
  return host.querySelector<HTMLButtonElement>('button[aria-label="Отправить сообщение"]')!;
}

async function deliverSessionSnapshot(
  stores: AppStores,
  session: Session,
  nodeEpoch = "epoch-1",
  seq = 1,
): Promise<void> {
  stores.session.open("node-local", session.id);
  await flushAll();
  stores.session.handleFrame({
    type: "session.snapshot",
    subId: stores.session.activeSubId!,
    nodeId: "node-local",
    sessionId: session.id,
    nodeEpoch,
    seq,
    state: {
      session,
      streams: [makeRootStream({ sessionId: session.id })],
      events: [],
      queue: [],
      dialogs: [],
      projects: [],
      sandboxRestartRequired: false,
    },
  });
  await flushAll();
}

function createColdStartStores(listNodes: ZavodApi["listNodes"]): AppStores {
  const stores = createTestStores({ listNodes });
  stores.shell.localNodeId = null;
  stores.shell.nodes = {};
  stores.shell.sessionsByNode = {};
  stores.shell.nodeSummarySynced = {};
  vi.spyOn(stores.ws, "send").mockReturnValue(true);
  return stores;
}

describe("Home first-send draft, single textarea continuity, and recovery UI", () => {
  let host: HTMLDivElement;
  let mounted: Array<ReturnType<typeof mount>>;

  async function mountApp(
    stores: AppStores,
    opts: { viewportWidth?: number; openRight?: boolean } = {},
  ): Promise<LayoutStore> {
    const layout = new LayoutStore({
      viewportWidth: opts.viewportWidth ?? 1365,
      storage: null,
    });
    if (opts.openRight) layout.openRight();
    mounted.push(mount(App, { target: host, props: { stores, layout, autoStart: false } }));
    await flushAll();
    return layout;
  }

  beforeEach(() => {
    window.sessionStorage.clear();
    host = document.createElement("div");
    document.body.appendChild(host);
    window.history.replaceState(null, "", "/");
    mounted = [];
  });

  afterEach(() => {
    while (mounted.length > 0) unmount(mounted.pop()!);
    host.remove();
    window.sessionStorage.clear();
    vi.restoreAllMocks();
  });

  it("opens home draft by default, preserves text/selection/title across navigation via ZAVOD, keeps sidebar filter, and never unmounts textarea", async () => {
    const stores = createTestStores();
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    stores.archive.selectedNodeFilter = "node-local";
    await mountApp(stores, { openRight: true });

    expect(stores.session.activeSessionId).toBeNull();
    // On wide desktop draft, nothing floats on the right and the right header toggle is hidden
    expect(host.querySelector('[data-testid="floating-details"]')).toBeNull();
    expect(host.querySelector('[data-testid="details-toggle-btn"]')).toBeNull();
    // Single online node hides redundant node picker
    expect(host.querySelector('[data-testid="draft-node"]')).toBeNull();

    const textarea = textareaEl(host);
    textarea.focus();
    setInputValue(textarea, "Draft message for selection check");
    textarea.setSelectionRange(6, 13);
    textarea.dispatchEvent(new Event("select", { bubbles: true }));

    // Optional title edited via header control
    host.querySelector<HTMLButtonElement>('[data-testid="draft-title"]')!.click();
    await flushAll();
    const titleInput = host.querySelector<HTMLInputElement>(
      'input[aria-label="Название новой сессии"]',
    )!;
    setInputValue(titleInput, "Мой черновик");
    submitForm(titleInput);
    await flushAll();
    expect(
      host.querySelector('[data-testid="new-session-title"]')?.textContent?.trim(),
    ).toBe("Мой черновик");

    // Navigate to existing session -> same physical textarea
    await deliverSessionSnapshot(stores, makeSession({ id: "sess-1" }));
    expect(textareaEl(host)).toBe(textarea);

    // Return via ZAVOD wordmark -> restores draft text, selection, title, and keeps sidebar filter
    host.querySelector<HTMLButtonElement>('[data-testid="sidebar-brand-home-btn"]')!.click();
    await flushAll();

    expect(stores.session.activeSessionId).toBeNull();
    expect(stores.archive.selectedNodeFilter).toBe("node-local");
    expect(textareaEl(host)).toBe(textarea);
    expect(textarea.value).toBe("Draft message for selection check");
    expect(textarea.selectionStart).toBe(6);
    expect(textarea.selectionEnd).toBe(13);
    expect(
      host.querySelector('[data-testid="new-session-title"]')?.textContent?.trim(),
    ).toBe("Мой черновик");
  });

  it("shows duplicate-name nodes with IDs and requires explicit file confirmation after switching target node", async () => {
    const stores = createTestStores();
    stores.shell.nodes = {
      ...stores.shell.nodes,
      "node-remote-2": makeRemoteNode(
        stores.shell.nodes["node-local"],
        "node-remote-2",
        "work-mac",
      ),
    };
    await mountApp(stores);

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
    expect(sendButton(host).disabled).toBe(true);

    // Confirm file for new node -> send becomes enabled
    findButtonByText(fileRow, "Подтвердить", false).click();
    await flushAll();
    expect(fileRow.dataset.fileStatus).toBe("pending");
    expect(sendButton(host).disabled).toBe(false);
  });

  it("blocks parallel second send on a partially created session card and completes after explicit continue", async () => {
    const created = makeSession({ id: "sess-partial", title: "Partial session" });
    const createSession = vi.fn<ZavodApi["createSession"]>(async (_nodeId, commandId) => ({
      commandId,
      created: true,
      session: created,
    }));
    const submitInput = vi
      .fn<ZavodApi["submitInput"]>()
      .mockRejectedValueOnce(new ApiError(502, "peer_outcome_uncertain", "Tunnel dropped"))
      .mockImplementationOnce(async (_nodeId, _sessionId, commandId) => ({
        commandId,
        mode: "send" as const,
        accepted: true,
        replayed: true,
        deliveryAttemptId: "del-1",
        deliveryState: "delivered" as const,
      }));

    const stores = createTestStores({ createSession, submitInput });
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    await mountApp(stores);

    stores.firstSend.setText("First message");
    await flushAll();
    sendButton(host).click();
    await flushAll();

    const attemptPanel = host.querySelector<HTMLElement>('[data-testid="draft-attempt-panel"]')!;
    expect(attemptPanel).not.toBeNull();
    expect(attemptPanel.textContent).toContain("Ответ на отправку сообщения не получен");

    // Opening the created session locks its composer against a parallel second first-send
    host.querySelector<HTMLButtonElement>('[data-testid="draft-open-created"]')!.click();
    await flushAll();
    await deliverSessionSnapshot(stores, created);

    const lockBanner = host.querySelector<HTMLElement>(
      '[data-testid="session-first-send-lock-banner"]',
    )!;
    expect(lockBanner).not.toBeNull();
    expect(sendButton(host).disabled).toBe(true);

    // Return to draft via banner and continue -> replays same input commandId and navigates cleanly to sess-partial
    lockBanner.querySelector<HTMLButtonElement>("button")!.click();
    await flushAll();
    host.querySelector<HTMLButtonElement>('[data-testid="draft-continue"]')!.click();
    await flushAll();

    expect(createSession).toHaveBeenCalledTimes(1);
    expect(submitInput).toHaveBeenCalledTimes(2);
    expect(submitInput.mock.calls[1][2]).toBe(submitInput.mock.calls[0][2]);
    expect(stores.firstSend.attempt).toBeNull();
    expect(stores.session.activeSessionId).toBe("sess-partial");
  });

  it("supports project picker search, live multi-select, manual validation, parent coverage, drawer removal, and Escape preservation", async () => {
    const listKnownProjects = vi.fn<ZavodApi["listKnownProjects"]>().mockResolvedValue({
      paths: [
        "/Users/demo/repos/zavod-next",
        "/Users/demo/repos/zavod-next/subpkg",
        "/Users/demo/work/zavod-next",
        "/Users/demo/repos/fleet",
      ],
    });
    const stores = createTestStores({ listKnownProjects });
    await mountApp(stores);

    const trigger = host.querySelector<HTMLButtonElement>('[data-testid="draft-projects"]')!;
    expect(trigger.textContent).toContain("Проекты");

    trigger.click();
    await flushAll();
    const menu = document.body.querySelector<HTMLElement>('[data-testid="draft-projects-menu"]')!;
    const searchInput = menu.querySelector<HTMLInputElement>(
      'input[aria-label="Поиск проекта по имени или пути"]',
    )!;
    expect(document.activeElement).toBe(searchInput);

    const findPathBtn = (path: string) =>
      findButtonByText(menu.querySelector('[data-testid="projects-list"]')!, path, false);

    // Live-toggle child and parent across search query changes -> selections apply immediately without Apply
    findPathBtn("/Users/demo/repos/zavod-next/subpkg").click();
    await flushAll();
    setInputValue(searchInput, "fleet");
    await flushAll();
    findPathBtn("/Users/demo/repos/fleet").click();
    await flushAll();
    setInputValue(searchInput, "");
    await flushAll();
    findPathBtn("/Users/demo/repos/zavod-next").click();
    await flushAll();

    // Unified path mode validates unsafe/Windows paths and adds valid POSIX folders live
    for (const badPath of ["/tmp/../etc", "C:\\work\\app"]) {
      setInputValue(searchInput, badPath);
      await flushAll();
      searchInput.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
      await flushAll();
      expect(menu.querySelector('[data-testid="project-path-error"]')).not.toBeNull();
    }
    setInputValue(searchInput, "/tmp/plain-folder");
    await flushAll();
    searchInput.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
    await flushAll();
    expect(menu.querySelector('[data-testid="project-path-error"]')).toBeNull();

    // Parent covers subpkg: honest notice explains only parent is sent
    const coveredNotice = menu.querySelector('[data-testid="projects-covered-notice"]');
    expect(coveredNotice?.textContent).toContain("только родитель");
    expect(coveredNotice?.textContent).toContain("символической ссылки");

    // 3 effective paths (+1 covered) -> remove fleet from expanded drawer -> 2 left
    const summaryBtn = menu.querySelector<HTMLButtonElement>(
      '[data-testid="projects-footer-summary"]',
    )!;
    expect(summaryBtn.textContent).toContain("Выбрано: 3");
    summaryBtn.click();
    await flushAll();
    const drawer = menu.querySelector<HTMLElement>('[data-testid="projects-selected-drawer"]')!;
    drawer
      .querySelector<HTMLButtonElement>(
        'button[aria-label="Убрать проект /Users/demo/repos/fleet"]',
      )!
      .click();
    await flushAll();
    expect(summaryBtn.textContent).toContain("Выбрано: 2");

    // Closing via close button keeps live selections and returns focus to trigger
    menu
      .querySelector<HTMLButtonElement>('button[aria-label="Закрыть выбор проектов"]')!
      .click();
    await flushAll();
    expect(stores.firstSend.draft.projectPaths).toEqual([
      "/Users/demo/repos/zavod-next/subpkg",
      "/Users/demo/repos/zavod-next",
      "/tmp/plain-folder",
    ]);
    expect(document.activeElement).toBe(trigger);

    // Reopen preserves selected paths; clear-all resets live to empty
    trigger.click();
    await flushAll();
    const reopened = document.body.querySelector<HTMLElement>(
      '[data-testid="draft-projects-menu"]',
    )!;
    expect(
      reopened.querySelector('[data-testid="projects-footer-summary"]')?.textContent,
    ).toContain("Выбрано: 2");
    reopened.querySelector<HTMLButtonElement>('[data-testid="projects-clear-all"]')!.click();
    await flushAll();
    expect(stores.firstSend.draft.projectPaths).toEqual([]);
  });

  it("closes project picker and ignores late known-projects responses on node switch", async () => {
    let resolveOldNodeProjects!: (value: { paths: string[] }) => void;
    const listKnownProjects = vi
      .fn<ZavodApi["listKnownProjects"]>()
      .mockResolvedValueOnce({ paths: ["/Users/demo/repos/zavod-next"] })
      .mockImplementationOnce(
        () =>
          new Promise<{ paths: string[] }>((resolve) => {
            resolveOldNodeProjects = resolve;
          }),
      );

    const stores = createTestStores({ listKnownProjects });
    stores.shell.nodes = {
      ...stores.shell.nodes,
      "node-remote": makeRemoteNode(stores.shell.nodes["node-local"], "node-remote", "home-vm"),
    };
    await mountApp(stores);

    stores.firstSend.setProjectPaths(["/Users/demo/repos/zavod-next"]);
    host.querySelector<HTMLButtonElement>('[data-testid="draft-projects"]')!.click();
    await flushAll();
    void stores.firstSend.knownProjects.load("node-local");
    await flushAll();

    stores.firstSend.setNodeId("node-remote");
    await flushAll();
    expect(document.body.querySelector('[data-testid="draft-projects-menu"]')).toBeNull();
    expect(stores.firstSend.draft.projectPaths).toEqual([]);

    resolveOldNodeProjects({ paths: ["/stale/old-node-path"] });
    await flushAll();
    expect(stores.firstSend.knownProjects.get("node-local").paths).not.toContain(
      "/stale/old-node-path",
    );
    expect(stores.firstSend.knownProjects.get("node-remote").paths).toEqual([]);
  });

  it("switches agy approval in the same menu as native modes without editing defaults", async () => {
    const stores = createTestStores();
    const node = stores.shell.nodes["node-local"];
    node.capabilities = [{
      ...node.capabilities[0],
      harness: "agy",
      permissionModes: ["default", "auto", "plan", "zavod-auto-approve"],
      permissionModeKinds: { default: "manual", auto: "automatic", plan: "plan", "zavod-auto-approve": "zavod_auto_approve" },
      defaultPermissionMode: "auto",
    }];
    await mountApp(stores);
    const trigger = host.querySelector<HTMLButtonElement>('[data-testid="composer-access"]')!;
    expect(trigger.getAttribute("aria-label")).toContain("Авто");
    stores.preferences.setHarnessDefaultMode("agy", "zavod-auto-approve");
    await flushAll();
    expect(stores.firstSend.draft.permissionMode).toBe("zavod-auto-approve");
    stores.preferences.setHarnessDefaultMode("agy", "");
    await flushAll();
    expect(stores.firstSend.draft.permissionMode).toBe("auto");
    for (const [mode, label] of [["zavod-auto-approve", "Автоподтверждение"], ["plan", "План"]]) {
      trigger.click();
      await flushAll();
      const menu = document.querySelector('[data-testid="composer-access-menu"]')!;
      const row = menu.querySelector<HTMLButtonElement>(`[data-permission-mode="${mode}"]`)!;
      expect(row.textContent).toContain(label);
      row.click();
      await flushAll();
      expect(stores.firstSend.draft.permissionMode).toBe(mode);
      expect(trigger.dataset.elevated).toBe(mode === "plan" ? "false" : "true");
      expect(stores.preferences.harnessDefaultModes).toEqual({});
    }
    stores.preferences.setHarnessDefaultMode("agy", "zavod-auto-approve");
    await flushAll();
    expect(stores.firstSend.draft.permissionMode).toBe("plan");
  });

  it("handles elevated never access, capability conflict banner, send button contrast, and 320px phone controls", async () => {
    const stores = createTestStores();
    stores.shell.nodes["node-local"] = {
      ...stores.shell.nodes["node-local"],
      capabilities: [
        {
          ...stores.shell.nodes["node-local"].capabilities[0],
          models: [{ id: "gpt-5.4", displayName: "GPT-5.4", thinkingLevels: ["low", "high"] }],
          permissionModes: ["on-request", "untrusted", "never"],
          permissionModeKinds: {
            "on-request": "workspace_on_request",
            untrusted: "workspace_untrusted",
            never: "unrestricted",
          },
        },
      ],
    };
    await mountApp(stores, { viewportWidth: 320 });

    // Inactive send button uses dark muted contrast (not bright primary bg)
    const sendBtn = sendButton(host);
    expect(sendBtn.disabled).toBe(true);
    expect(sendBtn.className).toContain("bg-bg-elevated");
    expect(sendBtn.className).toContain("text-text-muted");

    // Default mode is on-request (never is NOT auto-selected); phone uses single-row 44x44 icon-only access button
    expect(stores.firstSend.draft.permissionMode).toBe("on-request");
    expect(
      host.querySelector<HTMLElement>('[data-testid="composer-controls-row"]')!.className,
    ).toContain("flex-nowrap");
    const accessTrigger = host.querySelector<HTMLButtonElement>('[data-testid="composer-access"]')!;
    expect(accessTrigger.dataset.elevated).toBe("false");
    expect(accessTrigger.className).toContain("h-11");
    expect(accessTrigger.className).toContain("w-11");
    expect(accessTrigger.textContent?.trim()).toBe("");
    expect(accessTrigger.getAttribute("aria-label")).toContain("В проекте");

    // One-click selection of "never" activates warm elevated accent
    accessTrigger.click();
    await flushAll();
    const neverBtn = document.body.querySelector<HTMLButtonElement>(
      '[data-testid="composer-access-menu"] button[data-permission-mode="never"]',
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
            permissionModeKinds: { "on-request": "workspace_on_request" },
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
    expect(conflictBanner.textContent).toContain("gpt-5.4");
    expect(conflictBanner.textContent).toContain("never");

    // Phone 320px: projects picker opens as bottom sheet and returns focus on Esc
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
  });

  it("distinguishes rejected session param PATCH (409) from network uncertainty in composer alert", async () => {
    const patchSession = vi
      .fn<ZavodApi["patchSession"]>()
      .mockRejectedValueOnce(new ApiError(409, "conflict", "Конфликт версии параметров"))
      .mockRejectedValueOnce(new ApiError(0, "network_error", "Connection dropped"));

    const stores = createTestStores({ patchSession });
    stores.shell.nodes["node-local"] = {
      ...stores.shell.nodes["node-local"],
      capabilities: [
        {
          ...stores.shell.nodes["node-local"].capabilities[0],
          permissionModes: ["on-request", "never"],
          permissionModeKinds: {
            "on-request": "workspace_on_request",
            never: "unrestricted",
          },
        },
      ],
    };
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    await mountApp(stores);
    await deliverSessionSnapshot(stores, makeSession({ id: "sess-1", permissionMode: "on-request" }));

    host.querySelector<HTMLButtonElement>('[data-testid="composer-access"]')!.click();
    await flushAll();
    document.body
      .querySelector<HTMLButtonElement>('button[data-permission-mode="never"]')!
      .click();
    await flushAll();

    const paramErr = host.querySelector<HTMLElement>('[data-testid="session-param-error"]')!;
    expect(paramErr.dataset.uncertain).toBe("false");
    expect(paramErr.textContent).toContain("Конфликт версии параметров");
    expect(paramErr.textContent).toContain("В настройках: on-request");
    expect(paramErr.textContent).toContain("Выбрано: never (отклонено)");
    expect(paramErr.textContent).not.toContain("Действует:");
    expect(stores.session.session?.permissionMode).toBe("on-request");

    // Network drop during PATCH reports uncertain outcome without claiming rejection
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
  });

  it("requires explicit confirmation before abandoning uncertain attempt, hides file removal while input is frozen, and preserves newly typed text", async () => {
    const createSession = vi.fn<ZavodApi["createSession"]>(async (_n, commandId) => ({
      commandId,
      created: true,
      session: makeSession({ id: "sess-uncertain" }),
    }));
    const putSessionUpload = vi.fn<ZavodApi["putSessionUpload"]>(async (_n, _s, id, file) => ({
      id,
      name: file.name,
      relativePath: `uploads/${id}-${file.name}`,
      mimeType: file.type || "text/plain",
      sizeBytes: file.size,
      createdAt: "2026-12-06T00:00:00Z",
    }));
    const submitInput = vi
      .fn<ZavodApi["submitInput"]>()
      .mockRejectedValueOnce(new ApiError(502, "peer_outcome_uncertain", "Tunnel dropped"));

    const stores = createTestStores({ createSession, putSessionUpload, submitInput });
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    await mountApp(stores);

    stores.firstSend.setText("Original prompt");
    stores.firstSend.addFiles([new File(["abc"], "spec.txt", { type: "text/plain" })]);
    await flushAll();
    sendButton(host).click();
    await flushAll();

    // File removal hidden while input is frozen
    const fileRow = host.querySelector<HTMLElement>('[data-testid="draft-file-row"]')!;
    expect(fileRow.dataset.fileStatus).toBe("accepted");
    expect(fileRow.querySelector("button")).toBeNull();

    // Clicking "Начать заново" opens inline warning and does NOT drop attempt in one click
    host.querySelector<HTMLButtonElement>('[data-testid="draft-abandon-trigger"]')!.click();
    await flushAll();
    expect(host.querySelector('[data-testid="draft-abandon-confirm"]')).not.toBeNull();
    expect(stores.firstSend.attempt).not.toBeNull();

    // Cancel keeps attempt intact
    host.querySelector<HTMLButtonElement>('[data-testid="draft-abandon-cancel-btn"]')!.click();
    await flushAll();
    expect(host.querySelector('[data-testid="draft-abandon-confirm"]')).toBeNull();
    expect(stores.firstSend.attempt).not.toBeNull();

    // User types different text and confirms abandon -> attempt cleared, local text preserved
    const textarea = textareaEl(host);
    setInputValue(textarea, "Другой локальный текст");
    await flushAll();
    host.querySelector<HTMLButtonElement>('[data-testid="draft-abandon-trigger"]')!.click();
    await flushAll();
    host.querySelector<HTMLButtonElement>('[data-testid="draft-abandon-confirm-btn"]')!.click();
    await flushAll();

    expect(stores.firstSend.attempt).toBeNull();
    expect(textarea.value).toBe("Другой локальный текст");
  });

  it("takes a draft with no installed agents to settings and keeps the text when an agent appears", async () => {
    const available = createTestStores().shell.nodes["node-local"];
    const listNodes = vi.fn<ZavodApi["listNodes"]>().mockResolvedValue({
      localNodeId: available.nodeId,
      nodes: [{ ...available, capabilities: [] }],
    });
    const stores = createColdStartStores(listNodes);
    await mountApp(stores, { viewportWidth: 390 });
    const setup = () => host.querySelector<HTMLButtonElement>('[data-testid="draft-agent-settings"]');
    expect(setup()).toBeNull();
    await stores.shell.loadNodes();
    await flushAll();
    setInputValue(textareaEl(host), "Keep my instructions");
    await flushAll();
    expect(sendButton(host).disabled).toBe(true);
    expect(setup()).not.toBeNull();
    setup()!.click();
    await flushAll();
    expect(document.querySelector('[data-testid="settings-section-agents"]')).not.toBeNull();
    stores.shell.handleFrame({
      type: "node.capabilities",
      nodeId: available.nodeId,
      capabilities: available.capabilities,
    });
    await flushAll();
    expect(setup()).toBeNull();
    expect(textareaEl(host).value).toBe("Keep my instructions");
  });

  it("ignores provisional WS-only nodes until REST confirms localNodeId, shows catalog errors, and flags early files", async () => {
    const localNode = createTestStores().shell.nodes["node-local"];
    const remoteNode = makeRemoteNode(localNode, "node-remote", "remote-vm");
    let resolveNodes!: (value: { localNodeId: string; nodes: NodeInfo[] }) => void;
    const listNodes = vi
      .fn<ZavodApi["listNodes"]>()
      .mockRejectedValueOnce(new Error("Gateway timeout"))
      .mockImplementationOnce(
        () =>
          new Promise<{ localNodeId: string; nodes: NodeInfo[] }>((resolve) => {
            resolveNodes = resolve;
          }),
      );

    const stores = createColdStartStores(listNodes);
    await mountApp(stores);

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
    expect(sendButton(host).disabled).toBe(true);

    // Typed text and early file survive while waiting for REST
    const textarea = textareaEl(host);
    setInputValue(textarea, "Typed during startup race");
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

    // Retry resolves full catalog -> picks localNodeId and flags early file for confirmation
    host.querySelector<HTMLButtonElement>('[data-testid="draft-nodes-retry"]')!.click();
    await flushAll();
    expect(stores.firstSend.draft.nodeId).toBeNull();

    resolveNodes({ localNodeId: "node-local", nodes: [remoteNode, localNode] });
    await flushAll();
    expect(stores.firstSend.draft.nodeId).toBe("node-local");
    expect(textarea.value).toBe("Typed during startup race");
    expect(host.querySelector('[data-testid="draft-nodes-error"]')).toBeNull();
    expect(
      host.querySelector<HTMLElement>('[data-testid="draft-file-row"]')!.dataset.fileStatus,
    ).toBe("needs_node_confirmation");
    expect(sendButton(host).disabled).toBe(true);
  });

  it("never overrides explicit user node selection when delayed REST catalog resolves", async () => {
    const localNode = createTestStores().shell.nodes["node-local"];
    const remoteNode = makeRemoteNode(localNode, "node-remote", "remote-vm");
    let resolveLateNodes!: (value: { localNodeId: string; nodes: NodeInfo[] }) => void;
    const listNodes = vi.fn<ZavodApi["listNodes"]>(
      () =>
        new Promise<{ localNodeId: string; nodes: NodeInfo[] }>((resolve) => {
          resolveLateNodes = resolve;
        }),
    );

    const stores = createColdStartStores(listNodes);
    await mountApp(stores);

    stores.shell.handleFrame({
      type: "shell.snapshot",
      nodeId: "node-remote",
      nodeEpoch: "epoch-r1",
      seq: 1,
      items: [],
    });
    const pendingLoad = stores.shell.loadNodes();
    await flushAll();

    stores.firstSend.setNodeId("node-remote");
    await flushAll();

    resolveLateNodes({ localNodeId: "node-local", nodes: [localNode, remoteNode] });
    await pendingLoad;
    await flushAll();
    expect(stores.firstSend.draft.nodeId).toBe("node-remote");
    expect(stores.firstSend.draft.harness).toBe("codex");
  });

  it("preserves last selected nodeId on the next clean form after success, including same-name replacement as unavailable and blocked", async () => {
    const created = makeSession({ id: "sess-remote-1", title: "Remote task" });
    const createSession = vi.fn<ZavodApi["createSession"]>(async (_nodeId, commandId) => ({
      commandId,
      created: true,
      session: created,
    }));
    const submitInput = vi.fn<ZavodApi["submitInput"]>(async (_nodeId, _sessionId, commandId) => ({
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
      "node-remote-old": makeRemoteNode(
        stores.shell.nodes["node-local"],
        "node-remote-old",
        "Build VM",
        {},
        {
          permissionModes: ["on-request", "never"],
          permissionModeKinds: {
            "on-request": "workspace_on_request",
            never: "unrestricted",
          },
        },
      ),
    };
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    await mountApp(stores);

    stores.firstSend.setNodeId("node-remote-old");
    stores.firstSend.setProjectPaths(["/srv/build"]);
    stores.firstSend.setPermissionMode("never");
    stores.firstSend.setText("Ship it");
    await flushAll();

    sendButton(host).click();
    await flushAll();
    expect(stores.session.activeSessionId).toBe("sess-remote-1");

    // Remote node disappears and is replaced by a different ID with the same name
    const restNodes = { ...stores.shell.nodes };
    delete restNodes["node-remote-old"];
    stores.shell.nodes = {
      ...restNodes,
      "node-remote-new": makeRemoteNode(
        stores.shell.nodes["node-local"],
        "node-remote-new",
        "Build VM",
        { nodeEpoch: "epoch-r2" },
      ),
    };
    await flushAll();

    // Next "+" opens clean form keeping the disappeared nodeId, blocked without silent switch
    host.querySelector<HTMLButtonElement>('[data-testid="sidebar-new-session-btn"]')!.click();
    await flushAll();

    expect(stores.session.activeSessionId).toBeNull();
    expect(stores.firstSend.draft).toMatchObject({
      nodeId: "node-remote-old",
      text: "",
      projectPaths: [],
    });
    expect(stores.firstSend.draft.permissionMode).not.toBe("never");
    expect(stores.firstSend.files).toEqual([]);
    expect(host.querySelector('[data-testid="draft-node"]')?.textContent).toContain(
      "Недоступна (node-remote-old)",
    );
    expect(sendButton(host).disabled).toBe(true);
  });

  it("keeps Stop available during an unfinished first send while blocking duplicate Stop and preserving write locks, drafts, and connectivity blocks", async () => {
    const geometry = installReadingGeometryMock();
    try {
    const mountHeldFirstSend = async (sessionId: string) => {
      while (mounted.length > 0) unmount(mounted.pop()!);
      window.history.replaceState(null, "", "/");
      const created = makeSession({
        id: sessionId,
        title: "Held first send",
        status: "running",
        queuePaused: true,
      });
      let resolveFirstInput!: (value: Awaited<ReturnType<ZavodApi["submitInput"]>>) => void;
      const submitInput = vi.fn<ZavodApi["submitInput"]>(
        () => new Promise((resolve) => { resolveFirstInput = resolve; }),
      );
      const stopSession = vi.fn<ZavodApi["stopSession"]>(async () => ({ ok: true }));
      const stores = createTestStores({
        createSession: vi.fn<ZavodApi["createSession"]>(async (_n, commandId) => ({
          commandId,
          created: true,
          session: created,
        })),
        submitInput,
        stopSession,
      });
      vi.spyOn(stores.ws, "send").mockReturnValue(true);
      await mountApp(stores);

      stores.firstSend.setText("Start long run");
      await flushAll();
      void stores.firstSend.submit();
      await flushAll();
      await deliverSessionSnapshot(stores, created);
      stores.session.queue = [{
        id: "q-1",
        sessionId,
        position: 1,
        intakeCommandId: "cmd-q-1",
        state: "queued",
        text: "Queued item",
        version: 1,
        createdAt: "2026-12-06T00:00:01Z",
        updatedAt: "2026-12-06T00:00:01Z",
      }];
      await flushAll();
      return { stores, submitInput, stopSession, resolveFirstInput };
    };

    const primaryBtn = () => host.querySelector<HTMLButtonElement>('[data-testid="composer-send"]')!;

    // 1. Primary Stop works during unfinished first send while other writes stay locked, and duplicate Stop is blocked
    const primaryRun = await mountHeldFirstSend("sess-held-primary");
    expect(host.querySelector('[data-testid="session-first-send-lock-banner"]')).not.toBeNull();
    expect(primaryBtn().dataset.action).toBe("stop");
    expect(primaryBtn().disabled).toBe(false);
    // Single Stop button only: no duplicate Stop inside the feed queue
    expect(
      host.querySelectorAll('button[data-action="stop"], button[aria-label="Остановить процесс сессии"]'),
    ).toHaveLength(1);
    expect(
      host.querySelector<HTMLButtonElement>('[data-testid="queue-resume-btn"]')!.disabled,
    ).toBe(true);
    expect(
      host.querySelector<HTMLButtonElement>('[data-testid="queue-edit-btn"]')!.disabled,
    ).toBe(true);
    expect(
      host.querySelector<HTMLButtonElement>('[data-testid="queue-delete-btn"]')!.disabled,
    ).toBe(true);

    primaryBtn().click();
    await flushAll();
    expect(primaryRun.stopSession).toHaveBeenCalledTimes(1);
    expect(primaryRun.stopSession).toHaveBeenLastCalledWith("node-local", "sess-held-primary");
    expect(primaryRun.stores.session.stopPhase).toBe("requested");
    expect(primaryBtn().disabled).toBe(true);

    // Duplicate Stop stays blocked while the first Stop outcome is still unknown
    primaryBtn().click();
    await primaryRun.stores.session.stop();
    await flushAll();
    expect(primaryRun.stopSession).toHaveBeenCalledTimes(1);

    // 2. Independent state: resyncing/disconnect block Stop; with draft text Queue stays locked while one-shot menu Stop works and preserves text
    const menuRun = await mountHeldFirstSend("sess-held-menu");
    menuRun.stores.session.resyncing = true;
    await flushAll();
    expect(primaryBtn().disabled).toBe(true);

    menuRun.stores.session.resyncing = false;
    menuRun.stores.ws.status = "disconnected";
    await flushAll();
    expect(primaryBtn().disabled).toBe(true);

    menuRun.stores.ws.status = "connected";
    await flushAll();
    expect(primaryBtn().disabled).toBe(false);

    const textarea = textareaEl(host);
    setInputValue(textarea, "Local session draft");
    await flushAll();
    expect(primaryBtn().getAttribute("aria-disabled")).toBe("true");
    primaryBtn().click();
    await flushAll();
    expect(menuRun.submitInput).toHaveBeenCalledTimes(1);

    primaryBtn().dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true }));
    await flushAll();
    document.body.querySelector<HTMLButtonElement>('[data-testid="composer-actions"] [data-action="stop"]')!.click();
    await flushAll();
    expect(menuRun.stopSession).toHaveBeenCalledTimes(1);
    expect(menuRun.stopSession).toHaveBeenLastCalledWith("node-local", "sess-held-menu");
    expect(textarea.value).toBe("Local session draft");
    expect(primaryBtn().disabled).toBe(true);

    // 3. Independent state: resolving first send unlocks queue editing, and Stop preserves the queued-message edit draft
    const queueEditRun = await mountHeldFirstSend("sess-held-queue");
    queueEditRun.resolveFirstInput({
      commandId: queueEditRun.submitInput.mock.calls[0][2],
      mode: "send",
      accepted: true,
      replayed: false,
      deliveryAttemptId: "del-1",
      deliveryState: "delivered",
    });
    await flushAll();
    host.querySelector<HTMLButtonElement>('[data-testid="queue-edit-btn"]')!.click();
    await flushAll();
    const queueEditTextarea = host.querySelector<HTMLTextAreaElement>(
      '[data-testid="queue-edit-textarea"]',
    )!;
    setInputValue(queueEditTextarea, "Edited queued draft");
    await flushAll();
    primaryBtn().click();
    await flushAll();
    expect(queueEditRun.stopSession).toHaveBeenCalledTimes(1);
    expect(queueEditRun.stopSession).toHaveBeenLastCalledWith("node-local", "sess-held-queue");
    expect(queueEditTextarea.value).toBe("Edited queued draft");
    } finally {
      geometry.restore();
    }
  });

  it("shows clear busy reason on initial session_busy 409 and allows safe continuation", async () => {
    const createSession = vi.fn<ZavodApi["createSession"]>(async (_n, commandId) => ({
      commandId,
      created: true,
      session: makeSession({ id: "sess-busy-ui", title: "Busy race" }),
    }));
    const submitInput = vi
      .fn<ZavodApi["submitInput"]>()
      .mockRejectedValueOnce(new ApiError(409, "conflict", "conflict: session is busy", { reason: "session_busy" }))
      .mockImplementationOnce(async (_n, _s, commandId, body) => ({
        commandId,
        mode: body.mode,
        accepted: true,
        replayed: false,
        deliveryAttemptId: "del-after-busy",
        deliveryState: "delivered" as const,
      }));
    const stores = createTestStores({ createSession, submitInput });
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    await mountApp(stores);

    setInputValue(textareaEl(host), "Wait for free session");
    await flushAll();
    sendButton(host).click();
    await flushAll();

    const panel = host.querySelector<HTMLElement>('[data-testid="draft-attempt-panel"]')!;
    expect(panel.textContent).toContain("Сессия сейчас занята");
    expect(panel.textContent).not.toContain("уже принята");
    host.querySelector<HTMLButtonElement>('[data-testid="draft-continue"]')!.click();
    await flushAll();
    expect(createSession).toHaveBeenCalledTimes(1);
    expect(submitInput).toHaveBeenCalledTimes(2);
    expect(stores.firstSend.attempt).toBeNull();
  });

  it("hides continue on confirmed create conflict and preserves draft on abandon", async () => {
    const stores = createTestStores({
      createSession: vi.fn<ZavodApi["createSession"]>().mockRejectedValueOnce(
        new ApiError(409, "conflict", "different body", { reason: "idempotency_key_conflict" }),
      ),
    });
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    await mountApp(stores);

    setInputValue(textareaEl(host), "Keep my draft on conflict");
    await flushAll();
    sendButton(host).click();
    await flushAll();

    expect(host.querySelector('[data-testid="draft-attempt-panel"]')?.textContent).toContain(
      "Конфликт ключа создания сессии",
    );
    expect(host.querySelector('[data-testid="draft-continue"]')).toBeNull();

    host.querySelector<HTMLButtonElement>('[data-testid="draft-abandon-trigger"]')!.click();
    await flushAll();
    host.querySelector<HTMLButtonElement>('[data-testid="draft-abandon-confirm-btn"]')!.click();
    await flushAll();
    expect(stores.firstSend.attempt).toBeNull();
    expect(textareaEl(host).value).toBe("Keep my draft on conflict");
  });

  async function setLocalCapabilities(
    stores: AppStores,
    capabilities: Capabilities[],
  ): Promise<void> {
    stores.shell.nodes = {
      ...stores.shell.nodes,
      "node-local": { ...stores.shell.nodes["node-local"], capabilities },
    };
    await flushAll();
  }

  async function openMenu(triggerTestId: string, menuTestId: string): Promise<HTMLElement> {
    host.querySelector<HTMLButtonElement>(`[data-testid="${triggerTestId}"]`)!.click();
    await flushAll();
    return document.body.querySelector<HTMLElement>(`[data-testid="${menuTestId}"]`)!;
  }

  async function closeMenu(menu: HTMLElement): Promise<void> {
    menu.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    await flushAll();
  }

  it("recovers stale draft parameters individually without global reset, handles single/empty executors, and keeps active-session menus honest", async () => {
    const createSession = vi.fn<ZavodApi["createSession"]>(async (_n, commandId, body) => ({
      commandId,
      created: true,
      session: makeSession({ id: "sess-default-model", harness: body.harness, modelId: undefined }),
    }));
    const submitInput = vi.fn<ZavodApi["submitInput"]>(async (_n, _s, commandId) => ({
      commandId,
      mode: "send" as const,
      accepted: true,
      replayed: false,
      deliveryAttemptId: "del-default",
      deliveryState: "delivered" as const,
    }));
    const putSessionUpload = vi.fn<ZavodApi["putSessionUpload"]>(async (_n, _s, id, file) => ({
      id,
      name: file.name,
      relativePath: `uploads/${id}-${file.name}`,
      mimeType: file.type || "text/plain",
      sizeBytes: file.size,
      createdAt: "2026-12-06T00:00:00Z",
    }));
    const patchSession = vi.fn<ZavodApi["patchSession"]>();
    const stores = createTestStores({ createSession, putSessionUpload, submitInput, patchSession });
    const baseCap = stores.shell.nodes["node-local"].capabilities[0];
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    await mountApp(stores);

    setInputValue(textareaEl(host), "Preserve my prompt");
    stores.firstSend.addFiles([new File(["data"], "spec.txt", { type: "text/plain" })]);
    await flushAll();

    // Simultaneous loss: models -> [] and permissions -> elevated-only; no global reset button
    await setLocalCapabilities(stores, [
      {
        ...baseCap,
        models: [],
        permissionModes: ["full-access"],
        permissionModeKinds: { "full-access": "unrestricted" },
      },
    ]);
    expect(host.querySelector('[data-testid="draft-reset-capabilities"]')).toBeNull();
    expect(sendButton(host).disabled).toBe(true);

    // Model menu clears ONLY model+thinking and omits redundant empty-model notices while stale
    const modelMenu = await openMenu("composer-model", "composer-model-menu");
    expect(modelMenu.textContent).not.toContain("Используется модель среды по умолчанию");
    expect(modelMenu.textContent).not.toContain("Список моделей пуст");
    modelMenu.querySelector<HTMLButtonElement>('[data-testid="composer-model-clear"]')!.click();
    await flushAll();
    expect(stores.firstSend.draft).toMatchObject({
      modelId: null,
      thinkingLevel: null,
      permissionMode: "workspace-write",
      text: "Preserve my prompt",
    });
    expect(stores.firstSend.files).toHaveLength(1);

    // Access menu refuses empty-value bypass when modes exist; user must pick an offered mode explicitly
    const accessMenu = await openMenu("composer-access", "composer-access-menu");
    expect(accessMenu.querySelector('[data-testid="composer-access-clear"]')).toBeNull();
    accessMenu.querySelector<HTMLButtonElement>('[data-permission-mode="full-access"]')!.click();
    await flushAll();
    expect(stores.firstSend.draft.permissionMode).toBe("full-access");

    // Disappeared executor with 1 fallback remains selectable; 0 executors avoids "Выберите другую"
    await setLocalCapabilities(stores, [{ ...baseCap, harness: "pi", models: [{ id: "sonnet", displayName: "Sonnet" }] }]);
    const fallbackMenu = await openMenu("composer-model", "composer-model-menu");
    findButtonByText(fallbackMenu, "pi").click();
    await flushAll();
    expect(stores.firstSend.draft.harness).toBe("pi");

    await setLocalCapabilities(stores, []);
    const conflictText = host.querySelector('[data-testid="draft-capability-conflict"]')?.textContent ?? "";
    expect(conflictText).toContain("нет доступных сред");
    expect(conflictText).not.toContain("Выберите другую");
    expect(stores.firstSend.draft.harness).toBe("pi");

    // Empty-models/empty-permissions executor submits cleanly without omitted fields
    await setLocalCapabilities(stores, [{ ...baseCap, harness: "pi", models: [], permissionModes: [] }]);
    stores.firstSend.setModelId(null);
    stores.firstSend.setPermissionMode(null);
    await flushAll();
    sendButton(host).click();
    await flushAll();
    expect(createSession).toHaveBeenCalledTimes(1);
    expect(createSession.mock.calls[0][2]).not.toHaveProperty("modelId");
    expect(createSession.mock.calls[0][2]).not.toHaveProperty("permissionMode");

    // Active session: no unsupported clear buttons, and unavailable access with empty modes disables both button and /access command
    await deliverSessionSnapshot(
      stores,
      makeSession({ id: "sess-live", harness: "pi", modelId: "retired", permissionMode: "retired-access" }),
    );
    await openMenu("composer-model", "composer-model-menu");
    expect(document.body.querySelector('[data-testid="composer-model-clear"]')).toBeNull();
    expect(host.querySelector<HTMLButtonElement>('[data-testid="composer-access"]')!.disabled).toBe(true);
    const ta = textareaEl(host);
    setInputValue(ta, "/access");
    ta.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
    await flushAll();
    expect(host.querySelector('[data-testid="composer-command-notice"]')?.textContent).toContain(
      "Режимы доступа недоступны",
    );
    expect(patchSession).not.toHaveBeenCalled();
  });

  it("exposes honest aria-pressed selection state across draft and active session menus", async () => {
    const patchSession = vi
      .fn<ZavodApi["patchSession"]>()
      .mockRejectedValueOnce(new ApiError(400, "bad_request", "Denied"))
      .mockResolvedValueOnce(makeSession({ id: "sess-a11y", permissionMode: "full-access" }));
    const stores = createTestStores({ patchSession });
    const baseCap = stores.shell.nodes["node-local"].capabilities[0];
    stores.shell.nodes = {
      "node-local": {
        ...stores.shell.nodes["node-local"],
        capabilities: [
          { ...baseCap, models: [{ id: "gpt-5.4", displayName: "GPT-5.4", thinkingLevels: ["low", "high"] }] },
          { ...baseCap, harness: "pi", models: [{ id: "sonnet", displayName: "Sonnet" }] },
        ],
      },
      "node-remote": makeRemoteNode(stores.shell.nodes["node-local"], "node-remote", "remote-vm"),
    };
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    await mountApp(stores);

    const nodeMenu = await openMenu("draft-node", "draft-node-menu");
    expect(nodeMenu.querySelector('button[aria-label="work-mac"]')?.getAttribute("aria-pressed")).toBe("true");
    expect(nodeMenu.querySelector('button[aria-label="remote-vm"]')?.getAttribute("aria-pressed")).toBe("false");
    await closeMenu(nodeMenu);

    const modelMenu = await openMenu("composer-model", "composer-model-menu");
    expect(findButtonByText(modelMenu, "codex").getAttribute("aria-pressed")).toBe("true");
    expect(findButtonByText(modelMenu, "GPT-5.4").getAttribute("aria-pressed")).toBe("true");
    expect(findButtonByText(modelMenu, "low").getAttribute("aria-pressed")).toBe("true");
    expect(findButtonByText(modelMenu, "high").getAttribute("aria-pressed")).toBe("false");
    await closeMenu(modelMenu);

    // Active session: stale value leaves options unpressed; rejected PATCH keeps actual pressed; WS update flips it
    await deliverSessionSnapshot(stores, makeSession({ id: "sess-a11y", permissionMode: "retired-mode" }));
    const staleMenu = await openMenu("composer-access", "composer-access-menu");
    expect(staleMenu.querySelector('[data-permission-mode="workspace-write"]')?.getAttribute("aria-pressed")).toBe("false");
    await closeMenu(staleMenu);

    await deliverSessionSnapshot(stores, makeSession({ id: "sess-a11y", permissionMode: "workspace-write" }));
    const liveMenu = await openMenu("composer-access", "composer-access-menu");
    liveMenu.querySelector<HTMLButtonElement>('[data-permission-mode="full-access"]')!.click();
    await flushAll();
    expect(liveMenu.querySelector('[data-permission-mode="workspace-write"]')?.getAttribute("aria-pressed")).toBe("true");
    expect(liveMenu.querySelector('[data-permission-mode="full-access"]')?.getAttribute("aria-pressed")).toBe("false");

    liveMenu.querySelector<HTMLButtonElement>('[data-permission-mode="full-access"]')!.click();
    await flushAll();
    expect(patchSession).toHaveBeenCalledTimes(2);
    stores.session.handleFrame({
      type: "session.events",
      subId: stores.session.activeSubId!,
      nodeId: "node-local",
      sessionId: "sess-a11y",
      nodeEpoch: "epoch-1",
      events: [{
        seq: 2,
        sessionId: "sess-a11y",
        streamId: "stream-root",
        createdAt: "2026-12-06T00:01:00Z",
        payload: {
          kind: "session",
          action: "updated",
          session: makeSession({ id: "sess-a11y", permissionMode: "full-access" }),
        },
      }],
    });
    await flushAll();
    const updatedMenu = await openMenu("composer-access", "composer-access-menu");
    expect(updatedMenu.querySelector('[data-permission-mode="full-access"]')?.getAttribute("aria-pressed")).toBe("true");
    expect(updatedMenu.querySelector('[data-permission-mode="workspace-write"]')?.getAttribute("aria-pressed")).toBe("false");
  });

  it("restores focus to the neighboring add button and preserves text and selection when clearing stale permission mode hides the access button", async () => {
    const stores = createTestStores();
    const baseCap = stores.shell.nodes["node-local"].capabilities[0];
    await mountApp(stores);

    const ta = textareaEl(host);
    ta.focus();
    setInputValue(ta, "Keep selection");
    ta.setSelectionRange(5, 14);
    ta.dispatchEvent(new Event("select", { bubbles: true }));

    await setLocalCapabilities(stores, [{ ...baseCap, permissionModes: [] }]);
    const menu = await openMenu("composer-access", "composer-access-menu");
    menu.querySelector<HTMLButtonElement>('[data-testid="composer-access-clear"]')!.click();
    await flushAll();

    expect(host.querySelector('[data-testid="composer-access"]')).toBeNull();
    expect(document.activeElement).toBe(
      host.querySelector<HTMLButtonElement>('[data-testid="composer-add"]'),
    );
    expect(ta.value).toBe("Keep selection");
    expect(ta.selectionStart).toBe(5);
    expect(ta.selectionEnd).toBe(14);
  });

  it("disables active-session param retry when the option disappears from capabilities and re-enables it on return", async () => {
    const patchSession = vi
      .fn<ZavodApi["patchSession"]>()
      .mockRejectedValueOnce(new ApiError(403, "forbidden", "Full access forbidden"))
      .mockResolvedValueOnce(makeSession({ id: "sess-a3", permissionMode: "never" }));
    const stores = createTestStores({ patchSession });
    const baseCap = stores.shell.nodes["node-local"].capabilities[0];
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    await mountApp(stores);
    await setLocalCapabilities(stores, [{ ...baseCap, permissionModes: ["on-request", "never"] }]);
    await deliverSessionSnapshot(stores, makeSession({ id: "sess-a3", permissionMode: "on-request" }));

    const menu = await openMenu("composer-access", "composer-access-menu");
    menu.querySelector<HTMLButtonElement>('[data-permission-mode="never"]')!.click();
    await flushAll();
    const alert = () => host.querySelector<HTMLElement>('[data-testid="session-param-error"]')!;
    expect(alert().dataset.uncertain).toBe("false");
    expect(findButtonByText(alert(), "Повторить").disabled).toBe(false);

    // Capabilities drop "never" -> Retry disabled with reason, no second PATCH; Dismiss stays enabled
    await setLocalCapabilities(stores, [{ ...baseCap, permissionModes: ["on-request"] }]);
    const disabledRetry = findButtonByText(alert(), "Повторить");
    expect(disabledRetry.disabled).toBe(true);
    expect(host.querySelector('[data-testid="session-param-retry-reason"]')?.textContent).toContain("never");
    expect(findButtonByText(alert(), "Скрыть").disabled).toBe(false);
    disabledRetry.click();
    await flushAll();
    expect(patchSession).toHaveBeenCalledTimes(1);

    // Capability returns -> Retry re-enabled and explicit click sends PATCH
    await setLocalCapabilities(stores, [{ ...baseCap, permissionModes: ["on-request", "never"] }]);
    findButtonByText(alert(), "Повторить").click();
    await flushAll();
    expect(patchSession).toHaveBeenCalledTimes(2);
    expect(patchSession.mock.calls[1][2]).toEqual({ permissionMode: "never" });
    expect(host.querySelector('[data-testid="session-param-error"]')).toBeNull();
  });

  it("keeps per-field session param errors and explicit saved confirmations isolated across permissionMode, modelId, and thinkingLevel", async () => {
    const patchSession = vi
      .fn<ZavodApi["patchSession"]>()
      .mockResolvedValueOnce(makeSession({ id: "sess-f2", permissionMode: "never" }))
      .mockRejectedValueOnce(new ApiError(503, "internal_error", "Unavailable"))
      .mockRejectedValueOnce(new ApiError(403, "forbidden", "Model denied"))
      .mockResolvedValueOnce(makeSession({ id: "sess-f2", thinkingLevel: "high" }))
      .mockResolvedValueOnce(makeSession({ id: "sess-f2", permissionMode: "never" }));

    const stores = createTestStores({ patchSession });
    const baseCap = stores.shell.nodes["node-local"].capabilities[0];
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    await mountApp(stores);
    await setLocalCapabilities(stores, [
      {
        ...baseCap,
        models: [
          { id: "gpt-5.4", displayName: "GPT-5.4", thinkingLevels: ["low", "high"] },
          { id: "o3", displayName: "o3", thinkingLevels: ["medium"] },
        ],
        permissionModes: ["on-request", "never"],
        permissionModeKinds: {
          "on-request": "workspace_on_request",
          never: "unrestricted",
        },
      },
    ]);
    await deliverSessionSnapshot(
      stores,
      makeSession({
        id: "sess-f2",
        permissionMode: "on-request",
        modelId: "gpt-5.4",
        thinkingLevel: "low",
      }),
    );

    const pushUpdated = async (seq: number, overrides: Partial<Session>) => {
      stores.session.handleFrame({
        type: "session.events",
        subId: stores.session.activeSubId!,
        nodeId: "node-local",
        sessionId: "sess-f2",
        nodeEpoch: "epoch-1",
        events: [
          {
            seq,
            sessionId: "sess-f2",
            streamId: "stream-root",
            createdAt: "2026-12-06T00:01:00Z",
            payload: {
              kind: "session",
              action: "updated",
              session: makeSession({ id: "sess-f2", ...overrides }),
            },
          },
        ],
      });
      await flushAll();
    };

    // Succeeding permissionMode shows explicit field+value confirmation in access menu only after WS matches
    const initialAccessMenu = await openMenu("composer-access", "composer-access-menu");
    initialAccessMenu.querySelector<HTMLButtonElement>('[data-permission-mode="never"]')!.click();
    await flushAll();
    await pushUpdated(2, { permissionMode: "never", modelId: "gpt-5.4", thinkingLevel: "low" });
    const reopenedAccessMenu = await openMenu("composer-access", "composer-access-menu");
    expect(
      reopenedAccessMenu.querySelector('[data-testid="composer-access-saved-note"]')?.textContent,
    ).toContain("Режим доступа «Полный доступ» сохранён в настройках сессии.");
    await closeMenu(reopenedAccessMenu);

    const checkModelMenu = await openMenu("composer-model", "composer-model-menu");
    expect(checkModelMenu.querySelector('[data-testid="composer-model-saved-note"]')).toBeNull();
    expect(checkModelMenu.querySelector('[data-testid="composer-thinking-saved-note"]')).toBeNull();
    await closeMenu(checkModelMenu);

    // 503 on permissionMode -> alert shown
    await pushUpdated(3, { permissionMode: "on-request", modelId: "gpt-5.4", thinkingLevel: "low" });
    const accessMenu = await openMenu("composer-access", "composer-access-menu");
    accessMenu.querySelector<HTMLButtonElement>('[data-permission-mode="never"]')!.click();
    await flushAll();
    expect(
      host.querySelector('[data-testid="session-param-error"][data-param-field="permissionMode"]'),
    ).not.toBeNull();

    // Same menu: 403 on modelId + success on thinkingLevel keeps model error and shows confirmation ONLY under thinking
    const modelMenu = await openMenu("composer-model", "composer-model-menu");
    findButtonByText(modelMenu, "o3").click();
    await flushAll();
    findButtonByText(modelMenu, "high").click();
    await flushAll();
    await pushUpdated(4, { permissionMode: "on-request", modelId: "gpt-5.4", thinkingLevel: "high" });

    const reopenedModelMenu = await openMenu("composer-model", "composer-model-menu");
    expect(reopenedModelMenu.querySelector('[data-testid="composer-model-saved-note"]')).toBeNull();
    expect(reopenedModelMenu.querySelector('[data-testid="composer-thinking-saved-note"]')).toBeNull();
    expect(findButtonByText(reopenedModelMenu, "high").getAttribute("aria-pressed")).toBe("true");
    expect(findButtonByText(reopenedModelMenu, "o3", false).textContent).toContain("отклонено");
    await closeMenu(reopenedModelMenu);

    expect(
      host.querySelector('[data-testid="session-param-error"][data-param-field="permissionMode"]'),
    ).not.toBeNull();
    expect(
      host.querySelector('[data-testid="session-param-error"][data-param-field="modelId"]'),
    ).not.toBeNull();

    // Retrying permissionMode clears only permissionMode alert; modelId alert stays
    const permAlert = host.querySelector<HTMLElement>(
      '[data-testid="session-param-error"][data-param-field="permissionMode"]',
    )!;
    findButtonByText(permAlert, "Повторить").click();
    await flushAll();
    expect(
      host.querySelector('[data-testid="session-param-error"][data-param-field="permissionMode"]'),
    ).toBeNull();
    expect(
      host.querySelector('[data-testid="session-param-error"][data-param-field="modelId"]'),
    ).not.toBeNull();

    // Dismissing modelId clears only its alert
    const modelAlert = host.querySelector<HTMLElement>(
      '[data-testid="session-param-error"][data-param-field="modelId"]',
    )!;
    findButtonByText(modelAlert, "Скрыть").click();
    await flushAll();
    expect(host.querySelector('[data-testid="session-param-error"]')).toBeNull();
  });

  it("preserves late and existing session param failures across A->B->A navigation and unmount, and resolves on authoritative WS update", async () => {
    let rejectPatchA!: (err: Error) => void;
    const patchSession = vi
      .fn<ZavodApi["patchSession"]>()
      .mockImplementationOnce(
        () =>
          new Promise<Session>((_res, rej) => {
            rejectPatchA = rej;
          }),
      );

    const stores = createTestStores({ patchSession });
    const baseCap = stores.shell.nodes["node-local"].capabilities[0];
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    await mountApp(stores);
    await setLocalCapabilities(stores, [{ ...baseCap, permissionModes: ["on-request", "never"] }]);

    const sessA = makeSession({ id: "sess-A", permissionMode: "on-request" });
    const sessB = makeSession({ id: "sess-B", permissionMode: "on-request" });
    await deliverSessionSnapshot(stores, sessA);

    // Trigger edit in A, navigate to B before failure arrives
    const accessMenu = await openMenu("composer-access", "composer-access-menu");
    accessMenu.querySelector<HTMLButtonElement>('[data-permission-mode="never"]')!.click();
    await flushAll();
    await deliverSessionSnapshot(stores, sessB);

    // Late 503 for A arrives while viewing B -> must not show in B
    rejectPatchA(new ApiError(503, "internal_error", "Delayed failure"));
    await flushAll();
    expect(host.querySelector('[data-testid="session-param-error"]')).toBeNull();

    // Return to A -> late failure is visible for A
    await deliverSessionSnapshot(stores, sessA);
    const alertA = host.querySelector<HTMLElement>(
      '[data-testid="session-param-error"][data-param-field="permissionMode"]',
    )!;
    expect(alertA).not.toBeNull();
    expect(alertA.dataset.uncertain).toBe("true");

    // Unmount and remount App with the same stores -> failure survives
    unmount(mounted.pop()!);
    await mountApp(stores);
    expect(
      host.querySelector('[data-testid="session-param-error"][data-param-field="permissionMode"]'),
    ).not.toBeNull();

    // Authoritative WS event confirming permissionMode="never" resolves the uncertain alert
    stores.session.handleFrame({
      type: "session.events",
      subId: stores.session.activeSubId!,
      nodeId: "node-local",
      sessionId: "sess-A",
      nodeEpoch: "epoch-1",
      events: [
        {
          seq: 2,
          sessionId: "sess-A",
          streamId: "stream-root",
          createdAt: "2026-12-06T00:02:00Z",
          payload: {
            kind: "session",
            action: "updated",
            session: makeSession({ id: "sess-A", permissionMode: "never" }),
          },
        },
      ],
    });
    await flushAll();
    expect(host.querySelector('[data-testid="session-param-error"]')).toBeNull();
  });

  it("reconciles delayed session param confirmations on return and across epoch changes without showing stale notes", async () => {
    let resolvePatch1!: (value: Session) => void;
    let resolvePatch2!: (value: Session) => void;
    const patchSession = vi
      .fn<ZavodApi["patchSession"]>()
      .mockImplementationOnce(() => new Promise<Session>((res) => { resolvePatch1 = res; }))
      .mockImplementationOnce(() => new Promise<Session>((res) => { resolvePatch2 = res; }));

    const stores = createTestStores({ patchSession });
    const baseCap = stores.shell.nodes["node-local"].capabilities[0];
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    await mountApp(stores);
    await setLocalCapabilities(stores, [
      {
        ...baseCap,
        models: [{ id: "gpt-5.4", displayName: "GPT-5.4", thinkingLevels: ["low", "high"] }],
      },
    ]);

    const sessA = makeSession({ id: "sess-ret-A", modelId: "gpt-5.4", thinkingLevel: "low" });
    const sessB = makeSession({ id: "sess-ret-B", modelId: "gpt-5.4", thinkingLevel: "low" });
    await deliverSessionSnapshot(stores, sessA, "epoch-1", 10);

    // Delayed PATCH starts on A, user switches to B, PATCH resolves while on B
    const menu1 = await openMenu("composer-model", "composer-model-menu");
    findButtonByText(menu1, "high").click();
    await flushAll();
    await deliverSessionSnapshot(stores, sessB, "epoch-1", 1);
    resolvePatch1(makeSession({ id: "sess-ret-A", modelId: "gpt-5.4", thinkingLevel: "high" }));
    await flushAll();

    // Return to A after epoch change (lower seq) with matching value -> confirmation shown
    await deliverSessionSnapshot(
      stores,
      makeSession({ id: "sess-ret-A", modelId: "gpt-5.4", thinkingLevel: "high" }),
      "epoch-2",
      1,
    );
    const menuOnReturn = await openMenu("composer-model", "composer-model-menu");
    expect(menuOnReturn.querySelector('[data-testid="composer-thinking-saved-note"]')).toBeNull();
    expect(findButtonByText(menuOnReturn, "high").getAttribute("aria-pressed")).toBe("true");
    await closeMenu(menuOnReturn);

    // Leaving A after settled confirmation and returning clears the old confirmation
    await deliverSessionSnapshot(stores, sessB, "epoch-2", 1);
    await deliverSessionSnapshot(
      stores,
      makeSession({ id: "sess-ret-A", modelId: "gpt-5.4", thinkingLevel: "high" }),
      "epoch-2",
      2,
    );
    const menuAfterLeave = await openMenu("composer-model", "composer-model-menu");
    expect(menuAfterLeave.querySelector('[data-testid="composer-thinking-saved-note"]')).toBeNull();

    // Second delayed PATCH for "low" resolves while on B, then epoch-3 snapshot still has "high" -> stale confirmation cleared
    findButtonByText(menuAfterLeave, "low").click();
    await flushAll();
    await deliverSessionSnapshot(stores, sessB, "epoch-2", 2);
    resolvePatch2(makeSession({ id: "sess-ret-A", modelId: "gpt-5.4", thinkingLevel: "low" }));
    await flushAll();

    await deliverSessionSnapshot(
      stores,
      makeSession({ id: "sess-ret-A", modelId: "gpt-5.4", thinkingLevel: "high" }),
      "epoch-3",
      1,
    );
    const menuSuperseded = await openMenu("composer-model", "composer-model-menu");
    expect(menuSuperseded.querySelector('[data-testid="composer-thinking-saved-note"]')).toBeNull();
    await closeMenu(menuSuperseded);

    // Later WS update to "low" without a new PATCH must not resurrect the cleared confirmation
    stores.session.handleFrame({
      type: "session.events",
      subId: stores.session.activeSubId!,
      nodeId: "node-local",
      sessionId: "sess-ret-A",
      nodeEpoch: "epoch-3",
      events: [
        {
          seq: 2,
          sessionId: "sess-ret-A",
          streamId: "stream-root",
          createdAt: "2026-12-06T00:03:00Z",
          payload: {
            kind: "session",
            action: "updated",
            session: makeSession({ id: "sess-ret-A", modelId: "gpt-5.4", thinkingLevel: "low" }),
          },
        },
      ],
    });
    await flushAll();
    const menuAfterLaterWs = await openMenu("composer-model", "composer-model-menu");
    expect(menuAfterLaterWs.querySelector('[data-testid="composer-thinking-saved-note"]')).toBeNull();
  });

  it("keeps Retry and Dismiss actions interactive in session param error alert on narrow phone", async () => {
    const patchSession = vi
      .fn<ZavodApi["patchSession"]>()
      .mockRejectedValueOnce(new ApiError(403, "forbidden", "Режим доступа отклонён политикой узла"))
      .mockRejectedValueOnce(new ApiError(403, "forbidden", "Режим доступа всё ещё отклонён"));
    const stores = createTestStores({ patchSession });
    const baseCap = stores.shell.nodes["node-local"].capabilities[0];
    vi.spyOn(stores.ws, "send").mockReturnValue(true);

    await mountApp(stores, { viewportWidth: 320 });
    await setLocalCapabilities(stores, [{ ...baseCap, permissionModes: ["on-request", "never"] }]);
    await deliverSessionSnapshot(stores, makeSession({ id: "sess-phone-alert", permissionMode: "on-request" }));

    const menu = await openMenu("composer-access", "composer-access-menu");
    menu.querySelector<HTMLButtonElement>('[data-permission-mode="never"]')!.click();
    await flushAll();

    const alertEl = () => host.querySelector<HTMLElement>('[data-testid="session-param-error"]');
    const retryBtn = () => findButtonByText(alertEl()!, "Повторить");
    const dismissBtn = () => findButtonByText(alertEl()!, "Скрыть");

    expect(alertEl()).not.toBeNull();
    expect(retryBtn().disabled).toBe(false);
    expect(dismissBtn().disabled).toBe(false);

    // Capability loss disables Retry with explanation while Dismiss stays interactive
    await setLocalCapabilities(stores, [{ ...baseCap, permissionModes: ["on-request"] }]);
    expect(retryBtn().disabled).toBe(true);
    expect(alertEl()?.querySelector('[data-testid="session-param-retry-reason"]')).not.toBeNull();
    expect(dismissBtn().disabled).toBe(false);

    // Restoring capability re-enables Retry; both Retry and Dismiss work cleanly on phone
    await setLocalCapabilities(stores, [{ ...baseCap, permissionModes: ["on-request", "never"] }]);
    expect(retryBtn().disabled).toBe(false);
    retryBtn().click();
    await flushAll();
    expect(patchSession).toHaveBeenCalledTimes(2);
    expect(alertEl()).not.toBeNull();

    dismissBtn().click();
    await flushAll();
    expect(alertEl()).toBeNull();
  });

  it("handles ACP auto-first/unknown modes, legacy nodes, metadata loss, and existing sessions", async () => {
    const stores = createTestStores();
    const baseCap = stores.shell.nodes["node-local"].capabilities[0];
    const acpCap: Capabilities = {
      ...baseCap,
      harness: "agy",
      permissionModes: ["auto", "full-readonly", "default", "plan"],
      permissionModeKinds: { default: "manual", auto: "automatic", plan: "plan" },
    };
    const legacyNode = makeRemoteNode(stores.shell.nodes["node-local"], "node-legacy", "Legacy VM", {}, {
      models: [
        { id: "gpt-5.4", displayName: "GPT-5.4", thinkingLevels: ["low", "high"] },
        { id: "o3", displayName: "o3", thinkingLevels: ["medium"] },
      ],
      permissionModes: ["on-request", "never"],
      permissionModeKinds: undefined,
    });
    stores.shell.nodes = {
      "node-local": { ...stores.shell.nodes["node-local"], capabilities: [acpCap] },
      "node-legacy": legacyNode,
    };
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    await mountApp(stores, { viewportWidth: 320 });

    // ACP auto-first picks confirmed ordinary "default" and labels auto/full-readonly honestly
    expect(stores.firstSend.draft.permissionMode).toBe("default");
    const menu = await openMenu("composer-access", "composer-access-menu");
    const autoBtn = menu.querySelector<HTMLButtonElement>('[data-permission-mode="auto"]')!;
    const fullReadonlyBtn = menu.querySelector<HTMLButtonElement>('[data-permission-mode="full-readonly"]')!;
    expect(autoBtn.dataset.elevated).toBe("true");
    expect(autoBtn.textContent).toContain("Авто");
    expect(autoBtn.textContent?.toLowerCase()).not.toContain("полный доступ");
    expect(fullReadonlyBtn.dataset.elevated).toBe("false");
    expect(fullReadonlyBtn.textContent).toContain("full-readonly");
    expect(fullReadonlyBtn.textContent).toContain("Режим среды");

    // Pick elevated "auto", switch to legacy node -> explicit choice required even after changing model
    autoBtn.click();
    await flushAll();
    expect(stores.firstSend.draft.permissionMode).toBe("auto");

    stores.firstSend.setNodeId("node-legacy");
    stores.firstSend.setText("Run on legacy");
    stores.firstSend.setModelId("o3");
    await flushAll();
    expect(stores.firstSend.draft.modelId).toBe("o3");
    expect(stores.firstSend.draft.permissionMode).toBeNull();
    expect(sendButton(host).disabled).toBe(true);

    // Back to local node, lose metadata -> conflict blocks send until 1-click re-confirm
    stores.firstSend.setNodeId("node-local");
    await flushAll();
    expect(stores.firstSend.draft.permissionMode).toBe("default");
    await setLocalCapabilities(stores, [{ ...acpCap, permissionModeKinds: undefined }]);
    expect(sendButton(host).disabled).toBe(true);
    const staleMenu = await openMenu("composer-access", "composer-access-menu");
    expect(staleMenu.querySelector('[data-testid="composer-access-metadata-changed"]')).not.toBeNull();
    staleMenu.querySelector<HTMLButtonElement>('[data-permission-mode="default"]')!.click();
    await flushAll();
    expect(sendButton(host).disabled).toBe(false);

    // Existing session keeps saved unknown permissionMode without mutating it
    await deliverSessionSnapshot(
      stores,
      makeSession({ id: "sess-existing", harness: "agy", permissionMode: "full-readonly" }),
    );
    expect(stores.session.session?.permissionMode).toBe("full-readonly");
    expect(
      host.querySelector<HTMLButtonElement>('[data-testid="composer-access"]')?.getAttribute("aria-label"),
    ).toContain("full-readonly");
  });

  it("persists home draft across simulated reload in sessionStorage and clears it on first send and reset", async () => {
    const created = makeSession({ id: "sess-reloaded", title: "Reloaded draft" });
    const createSession = vi.fn<ZavodApi["createSession"]>(async (_n, commandId) => ({
      commandId,
      created: true,
      session: created,
    }));
    const submitInput = vi.fn<ZavodApi["submitInput"]>(async (_n, _s, commandId) => ({
      commandId,
      mode: "send" as const,
      accepted: true,
      replayed: false,
      deliveryAttemptId: "del-reload",
      deliveryState: "delivered" as const,
    }));

    const stores1 = createTestStores(
      { createSession, submitInput },
      { firstSendStorage: window.sessionStorage },
    );
    const remoteNode = makeRemoteNode(stores1.shell.nodes["node-local"], "node-remote", "Build VM");
    stores1.shell.nodes = { ...stores1.shell.nodes, "node-remote": remoteNode };
    vi.spyOn(stores1.ws, "send").mockReturnValue(true);
    await mountApp(stores1);

    stores1.firstSend.setNodeId("node-remote");
    stores1.firstSend.setProjectPaths(["/srv/zavod-next", "/srv/docs"]);
    stores1.firstSend.setThinkingLevel("high");
    stores1.firstSend.setPermissionMode("full-access");
    stores1.firstSend.setTitle("Persist me");
    const ta1 = textareaEl(host);
    ta1.focus();
    setInputValue(ta1, "Draft text surviving Cmd+R reload");
    ta1.setSelectionRange(6, 10);
    ta1.dispatchEvent(new Event("select", { bubbles: true }));
    stores1.firstSend.addFiles([new File(["hello"], "spec.md", { type: "text/markdown" })]);
    await flushAll();

    expect(window.sessionStorage.getItem(FIRST_SEND_DRAFT_STORAGE_KEY)).toBeTruthy();

    // Simulate browser reload (unmount + construct fresh AppStores sharing window.sessionStorage)
    unmount(mounted.pop()!);
    const stores2 = createTestStores(
      { createSession, submitInput },
      { firstSendStorage: window.sessionStorage },
    );
    stores2.shell.nodes = { ...stores2.shell.nodes, "node-remote": remoteNode };
    vi.spyOn(stores2.ws, "send").mockReturnValue(true);
    await mountApp(stores2);

    const ta2 = textareaEl(host);
    expect(stores2.firstSend.draft).toMatchObject({
      text: "Draft text surviving Cmd+R reload",
      selection: { start: 6, end: 10 },
      nodeId: "node-remote",
      projectPaths: ["/srv/zavod-next", "/srv/docs"],
      harness: "codex",
      modelId: "gpt-5.4",
      thinkingLevel: "high",
      permissionMode: "full-access",
      permissionModeKind: "unrestricted",
      title: "Persist me",
    });
    expect(ta2.value).toBe("Draft text surviving Cmd+R reload");
    expect(ta2.selectionStart).toBe(6);
    expect(ta2.selectionEnd).toBe(10);
    expect(
      host.querySelector('[data-testid="new-session-title"]')?.textContent?.trim(),
    ).toBe("Persist me");

    // Non-intrusive reminder lists non-serializable files selected before reload and dismisses cleanly
    const attachmentNotice = host.querySelector<HTMLElement>(
      '[data-testid="draft-restored-attachments-notice"]',
    )!;
    expect(attachmentNotice).not.toBeNull();
    expect(attachmentNotice.textContent).toContain("spec.md");
    attachmentNotice.querySelector<HTMLButtonElement>("button")!.click();
    await flushAll();
    expect(host.querySelector('[data-testid="draft-restored-attachments-notice"]')).toBeNull();

    // Successful first send clears sessionStorage immediately so subsequent reload opens a clean form
    sendButton(host).click();
    await flushAll();
    expect(stores2.session.activeSessionId).toBe("sess-reloaded");
    expect(window.sessionStorage.getItem(FIRST_SEND_DRAFT_STORAGE_KEY)).toBeNull();

    unmount(mounted.pop()!);
    const stores3 = createTestStores({}, { firstSendStorage: window.sessionStorage });
    await mountApp(stores3);
    expect(stores3.firstSend.draft.text).toBe("");
    expect(stores3.firstSend.draft.title).toBe("");
    expect(stores3.firstSend.draft.projectPaths).toEqual([]);

    // Explicit reset() / startNewDraft() also clears sessionStorage immediately
    stores3.firstSend.setText("Temporary draft");
    expect(window.sessionStorage.getItem(FIRST_SEND_DRAFT_STORAGE_KEY)).toBeTruthy();
    stores3.firstSend.startNewDraft();
    expect(stores3.firstSend.draft.text).toBe("");
    expect(window.sessionStorage.getItem(FIRST_SEND_DRAFT_STORAGE_KEY)).toBeNull();

    // Restricted / throwing storage and corrupt JSON degrade safely without throwing
    const throwingStorage = {
      getItem: () => {
        throw new Error("SecurityError");
      },
      setItem: () => {
        throw new Error("QuotaExceededError");
      },
      removeItem: () => {
        throw new Error("SecurityError");
      },
    };
    const resilient = new FirstSendStore({
      api: stores3.api,
      getNode: (id) => stores3.shell.getNode(id),
      storage: throwingStorage,
    });
    resilient.setText("Still works in memory");
    expect(resilient.draft.text).toBe("Still works in memory");
    resilient.reset();
    expect(resilient.draft.text).toBe("");

    const corruptStorage = {
      getItem: () => "{not valid json",
      setItem: vi.fn(),
      removeItem: vi.fn(),
    };
    const fromCorrupt = new FirstSendStore({
      api: stores3.api,
      getNode: (id) => stores3.shell.getNode(id),
      storage: corruptStorage,
    });
    expect(fromCorrupt.draft.text).toBe("");
  });

  it("does not show a completed-session notice when returning to home view after late first-send completion", async () => {
    let releaseInput!: () => void;
    const inputGate = new Promise<void>((resolve) => {
      releaseInput = resolve;
    });
    const created = makeSession({ id: "sess-late", title: "Late session" });
    const other = makeSession({ id: "sess-other", title: "Other session" });
    const createSession = vi.fn<ZavodApi["createSession"]>(async (_nodeId, commandId) => ({
      commandId,
      created: true,
      session: created,
    }));
    const submitInput = vi.fn<ZavodApi["submitInput"]>(async (_nodeId, _sessionId, commandId) => {
      await inputGate;
      return {
        commandId,
        mode: "send" as const,
        accepted: true,
        replayed: false,
        deliveryAttemptId: "del-late",
        deliveryState: "delivered" as const,
      };
    });

    const stores = createTestStores({ createSession, submitInput });
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    await mountApp(stores);

    stores.firstSend.setText("Start in background");
    await flushAll();
    sendButton(host).click();
    await flushAll();

    // Leave home view while first-send input submission is still in flight.
    await deliverSessionSnapshot(stores, other);
    expect(stores.firstSend.onHomeView).toBe(false);

    releaseInput();
    await flushAll();
    expect(stores.session.activeSessionId).toBe("sess-other");

    // Return to home view to start another session: no stale completion banner should appear.
    stores.session.close();
    await flushAll();
    expect(stores.firstSend.onHomeView).toBe(true);
    expect(host.querySelector('[data-testid="draft-completed-notice"]')).toBeNull();
    expect(host.querySelector('[data-testid="draft-open-created"]')).toBeNull();
    expect(host.textContent).not.toContain("Сессия создана, первое сообщение доставлено.");
  });

  it("treats confirmed nodes without supportsCommandIntake as read-only across first-send, open sessions, and Stop hotkeys, and unlocks reactively on catalog update", async () => {
    let supported = false;
    const stopSession = vi.fn<ZavodApi["stopSession"]>().mockResolvedValue({ ok: true });
    const createSession = vi.fn<ZavodApi["createSession"]>();
    const submitInput = vi.fn<ZavodApi["submitInput"]>();

    const stores = createTestStores({
      stopSession,
      createSession,
      submitInput,
      listNodes: vi.fn<ZavodApi["listNodes"]>(async () => ({
        localNodeId: "node-local",
        nodes: [
          {
            ...stores.shell.nodes["node-local"],
            supportsCommandIntake: supported,
          },
        ],
      })),
    });
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    await stores.shell.loadNodes();
    await mountApp(stores);

    // 1. On Home draft: unsupported node blocks first-send launch.
    stores.firstSend.setText("Should stay blocked");
    await flushAll();
    expect(stores.intake.routeFor("node-local")).toEqual({ kind: "unsupported" });
    expect(sendButton(host).disabled).toBe(true);
    sendButton(host).click();
    await flushAll();
    expect(createSession).not.toHaveBeenCalled();

    // 2. Open running session: composer write and Stop (button + Cmd+.) are blocked.
    await deliverSessionSnapshot(stores, makeSession({ id: "sess-ro", status: "running" }));
    expect(sendButton(host)?.disabled ?? true).toBe(true);
    window.dispatchEvent(new KeyboardEvent("keydown", { key: ".", metaKey: true, bubbles: true }));
    await flushAll();
    expect(stopSession).not.toHaveBeenCalled();

    // 3. Catalog updates with supportsCommandIntake: true -> writes and Stop unlock immediately.
    supported = true;
    await stores.shell.loadNodes({ refresh: true });
    await flushAll();
    expect(stores.intake.routeFor("node-local")).toEqual({ kind: "addressed", nodeEpoch: "epoch-1" });
    window.dispatchEvent(new KeyboardEvent("keydown", { key: ".", metaKey: true, bubbles: true }));
    await flushAll();
    expect(stopSession).toHaveBeenCalledTimes(1);
  });

  it("auto-reconciles a restored first-send attempt after catalog confirmation without auto-creating or auto-sending", async () => {
    const storage = window.sessionStorage;
    storage.setItem(
      FIRST_SEND_DRAFT_STORAGE_KEY,
      JSON.stringify({
        draft: { text: "Restored message", nodeId: "node-local", harness: "codex" },
        pendingAttachmentNames: [],
        attempt: {
          nodeId: "node-local",
          nodeEpoch: "epoch-1",
          createCommandId: "cmd-create-reload",
          sessionId: null,
          attachmentIds: [],
          inputCommandId: null,
        },
      }),
    );

    const createSession = vi.fn<ZavodApi["createSession"]>();
    const submitInput = vi.fn<ZavodApi["submitInput"]>();
    const stores = createTestStores(
      { createSession, submitInput },
      { firstSendStorage: storage },
    );
    const lookupSpy = vi.fn(async (addr: { nodeId: string; nodeEpoch: string; commandId: string }) => ({
      ...addr,
      operation: "create_session" as const,
      sessionId: "sess-auto-reconciled",
      state: "applied" as const,
      replayed: false,
    }));
    stores.intake.configure({
      submit: vi.fn(),
      lookup: lookupSpy,
      errorStatus: () => 0,
    });
    vi.spyOn(stores.ws, "send").mockReturnValue(true);

    await mountApp(stores);
    await stores.shell.loadNodes();
    await flushAll();

    expect(lookupSpy).toHaveBeenCalledTimes(1);
    expect(stores.firstSend.attempt?.sessionId).toBe("sess-auto-reconciled");
    expect(stores.firstSend.attempt?.reconciliationState).toBe("ready");
    expect(createSession).not.toHaveBeenCalled();
    expect(submitInput).not.toHaveBeenCalled();
    expect(host.querySelector('[data-testid="draft-continue"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="draft-open-created"]')).not.toBeNull();
  });

  it("waits for WebSocket connection before auto-reconciling and opens already-delivered restored session unlocked", async () => {
    const storage = window.sessionStorage;
    storage.setItem(
      FIRST_SEND_DRAFT_STORAGE_KEY,
      JSON.stringify({
        draft: { text: "Already delivered before reload", nodeId: "node-local", harness: "codex" },
        pendingAttachmentNames: [],
        attempt: {
          nodeId: "node-local",
          nodeEpoch: "epoch-1",
          createCommandId: "cmd-create-ws-race",
          sessionId: "sess-delivered-reload",
          attachmentIds: [],
          inputCommandId: "cmd-input-ws-race",
        },
      }),
    );

    const stores = createTestStores({}, { firstSendStorage: storage });
    // Simulate real startup order: REST loadNodes finishes while WS is still connecting.
    stores.ws.status = "connecting";
    const lookupSpy = vi.fn(async (addr: { nodeId: string; nodeEpoch: string; commandId: string }) =>
      addr.commandId === "cmd-create-ws-race"
        ? {
            ...addr,
            operation: "create_session" as const,
            sessionId: "sess-delivered-reload",
            state: "applied" as const,
            replayed: false,
          }
        : {
            ...addr,
            operation: "submit_input" as const,
            sessionId: "sess-delivered-reload",
            state: "applied" as const,
            replayed: false,
            deliveryAttemptId: "att-delivered",
            deliveryState: "delivered" as const,
          },
    );
    stores.intake.configure({
      submit: vi.fn(),
      lookup: lookupSpy,
      errorStatus: () => 0,
    });
    vi.spyOn(stores.ws, "send").mockReturnValue(true);

    await mountApp(stores);
    await stores.shell.loadNodes();
    await flushAll();

    // Must not fail prematurely while WS is still connecting.
    expect(lookupSpy).not.toHaveBeenCalled();
    expect(stores.firstSend.attempt?.reconciliationState).toBe("pending");

    // Once WS connects, auto-reconcile runs, clears the restored attempt, and opens the session unlocked.
    stores.ws.status = "connected";
    await flushAll();

    expect(lookupSpy).toHaveBeenCalledTimes(2);
    expect(stores.firstSend.attempt).toBeNull();
    expect(storage.getItem(FIRST_SEND_DRAFT_STORAGE_KEY)).toBeNull();
    expect(stores.session.activeSessionId).toBe("sess-delivered-reload");

    await deliverSessionSnapshot(stores, makeSession({ id: "sess-delivered-reload", status: "idle" }));
    expect(host.textContent).not.toContain("Для этой сессии не завершена первая отправка");
  });

  it("shows validation alert, blocks createSession, and clears alert immediately when removing the oversized image", async () => {
    const createSession = vi.fn<ZavodApi["createSession"]>();
    const stores = createTestStores({ createSession });
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    await mountApp(stores);

    stores.firstSend.setText("Inspect oversized screenshot");
    stores.firstSend.addFiles([
      new File([new Uint8Array(11 * 1024 * 1024)], "oversized.png", {
        type: "image/png",
      }),
    ]);
    await flushAll();

    sendButton(host).click();
    await flushAll();

    expect(createSession).not.toHaveBeenCalled();
    expect(stores.firstSend.attempt).toBeNull();
    expect(stores.firstSend.recoveryNotice).toBeNull();
    const alert = host.querySelector<HTMLElement>('[data-testid="draft-validation-alert"]');
    expect(alert).not.toBeNull();
    expect(alert?.textContent).toContain("oversized.png");
    expect(alert?.textContent).toContain("10 МБ");

    // Removing the offending file immediately clears the validation banner without clicking dismiss.
    const removeFileBtn = host.querySelector<HTMLButtonElement>(
      'button[aria-label="Убрать oversized.png"]',
    );
    expect(removeFileBtn).not.toBeNull();
    removeFileBtn!.click();
    await flushAll();
    expect(host.querySelector('[data-testid="draft-validation-alert"]')).toBeNull();
  });
});
