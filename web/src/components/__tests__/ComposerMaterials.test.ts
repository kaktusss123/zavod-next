import { mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import App from "../../App.svelte";
import type { AttachmentRef, Schemas } from "../../gen/client.js";
import { ApiError, type ZavodApi } from "../../lib/api.js";
import type { AppStores } from "../../stores/app.svelte.js";
import { LayoutStore } from "../../stores/layout.svelte.js";
import {
  activateSession,
  createTestStores,
  flushAll,
} from "./shellFixtures.js";

function dispatchPaste(
  el: HTMLElement,
  opts: { files?: File[]; text?: string },
): ClipboardEvent {
  const event = new Event("paste", { bubbles: true, cancelable: true }) as ClipboardEvent;
  const files = opts.files ?? [];
  const text = opts.text ?? "";
  Object.defineProperty(event, "clipboardData", {
    value: {
      files,
      items: files.map((file) => ({ kind: "file", getAsFile: () => file })),
      getData: (type: string) => (type === "text/plain" ? text : ""),
    },
  });
  el.dispatchEvent(event);
  return event;
}

function dispatchDrop(el: HTMLElement, files: File[]): DragEvent {
  const event = new Event("drop", { bubbles: true, cancelable: true }) as DragEvent;
  Object.defineProperty(event, "dataTransfer", {
    value: { files, types: files.length > 0 ? ["Files"] : [] },
  });
  el.dispatchEvent(event);
  return event;
}

function typeAt(textarea: HTMLTextAreaElement, value: string, cursor = value.length): void {
  textarea.value = value;
  textarea.setSelectionRange(cursor, cursor);
  textarea.dispatchEvent(new Event("input", { bubbles: true }));
}

function pressKey(el: EventTarget, key: string): void {
  el.dispatchEvent(new KeyboardEvent("keydown", { key, bubbles: true }));
}

function makeAttachmentRef(id: string, name: string): AttachmentRef {
  return {
    id,
    name,
    relativePath: `uploads/${name}`,
    mimeType: "text/plain",
    sizeBytes: 12,
    createdAt: "2026-12-06T00:00:00Z",
  };
}

function stubObjectUrl(returnUrl: string) {
  const urlObj = URL as unknown as Record<string, unknown>;
  const saved = (["createObjectURL", "revokeObjectURL"] as const).map((key) => ({
    key,
    hadOwn: Object.prototype.hasOwnProperty.call(URL, key),
    orig: urlObj[key],
  }));
  const createObjectURL = vi.fn(() => returnUrl);
  const revokeObjectURL = vi.fn();
  const stubs = { createObjectURL, revokeObjectURL };

  for (const key of ["createObjectURL", "revokeObjectURL"] as const) {
    Object.defineProperty(URL, key, { configurable: true, writable: true, value: stubs[key] });
  }
  return {
    createObjectURL,
    revokeObjectURL,
    restore: () => {
      for (const { key, hadOwn, orig } of saved) {
        if (hadOwn) {
          Object.defineProperty(URL, key, { configurable: true, writable: true, value: orig });
        } else {
          delete urlObj[key];
        }
      }
    },
  };
}

function setTouchPhoneMedia(): () => void {
  const orig = window.matchMedia;
  window.matchMedia = ((query: string) => ({
    matches: query.includes("coarse") || query.includes("hover: none"),
    media: query,
    onchange: null,
    addListener: () => {},
    removeListener: () => {},
    addEventListener: () => {},
    removeEventListener: () => {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
  return () => {
    if (orig === undefined) {
      delete (window as { matchMedia?: typeof window.matchMedia }).matchMedia;
    } else {
      window.matchMedia = orig;
    }
  };
}

describe("Composer materials (+, @, keyboard, paste/drop, preview, session upload dedup)", () => {
  let host: HTMLDivElement;
  let mounted: Array<ReturnType<typeof mount>>;
  let cleanups: Array<() => void>;

  async function mountApp(stores: AppStores, viewportWidth = 1365): Promise<LayoutStore> {
    const layout = new LayoutStore({ viewportWidth, storage: null });
    mounted.push(mount(App, { target: host, props: { stores, layout, autoStart: false } }));
    await flushAll();
    return layout;
  }

  beforeEach(() => {
    host = document.createElement("div");
    document.body.appendChild(host);
    window.history.replaceState(null, "", "/");
    mounted = [];
    cleanups = [];
  });

  afterEach(() => {
    while (mounted.length > 0) unmount(mounted.pop()!);
    while (cleanups.length > 0) cleanups.pop()!();
    host.remove();
    vi.restoreAllMocks();
  });

  const jira = {
    product: "jira", edition: "datacenter", baseUrl: "https://tools.example.org/jira",
    scope: ["TEAM"], account: "Reader", email: "", cloudId: "",
  } satisfies Schemas["AtlassianConnection"];
  const issue = {
    key: "TEAM-7", title: "Inspect logs", status: "Open", url: jira.baseUrl + "/browse/TEAM-7",
  };

  function jiraApi() {
    return {
      status: vi.fn().mockResolvedValue({ connections: [jira] }),
      lookupJiraIssues: vi.fn(),
      connect: vi.fn(), disconnect: vi.fn(),
    };
  }

  async function openJira() {
    host.querySelector<HTMLButtonElement>('[data-testid="composer-add"]')!.click();
    await flushAll();
    document.querySelector<HTMLButtonElement>('[data-item-kind="jira-link"]')!.click();
    await flushAll();
  }

  async function lookup(text: string) {
    const field = document.querySelector<HTMLInputElement>('[aria-label="Поиск задачи Jira"]')!;
    field.value = text;
    field.dispatchEvent(new Event("input", { bubbles: true }));
    field.form!.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
    await flushAll();
    return field;
  }

  it.each([
    ["insertFromPaste", "", "First line\nSecond line"],
    ["deleteContentBackward", "\n", ""],
    ["historyUndo", "First line\nSecond line", ""],
    ["historyRedo", "First line\nSecond line", ""],
  ])("keeps a wrapped placeholder's height through %s until the next frame", async (inputType, before, after) => {
    await mountApp(createTestStores(), 390);
    const box = host.querySelector<HTMLTextAreaElement>("textarea.composer-textarea")!;
    typeAt(box, before);
    await flushAll();
    vi.spyOn(box, "getBoundingClientRect").mockReturnValue(new DOMRect(0, 0, 300, 59));
    box.dispatchEvent(new InputEvent("beforeinput", { bubbles: true, inputType }));
    expect(box.style.minHeight).toBe("59px");
    typeAt(box, after);
    expect(box.style.minHeight).toBe("59px");
    await new Promise(requestAnimationFrame);
    expect(box.style.minHeight).toBe("");
    expect(box.value).toBe(after);
  });

  it("keeps the draft height while replacing selected text, then allows shrinkage", async () => {
    await mountApp(createTestStores(), 390);
    const box = host.querySelector<HTMLTextAreaElement>("textarea.composer-textarea")!;
    typeAt(box, "First line\nSecond line\nThird line");
    await flushAll();
    const measure = vi.spyOn(box, "getBoundingClientRect").mockReturnValue(new DOMRect(0, 0, 300, 118));
    const replace = () => box.dispatchEvent(new InputEvent("beforeinput", {
      bubbles: true, inputType: "insertText", data: "Short",
    }));
    replace();
    expect(measure).not.toHaveBeenCalled();
    box.select();
    replace();
    expect(box.style.minHeight).toBe("118px");
    typeAt(box, "Short");
    await new Promise(requestAnimationFrame);
    expect(box.style.minHeight).toBe("");
    expect(box.value).toBe("Short");
  });

  it("routes a missing Jira login to the draft node's settings without changing the message", async () => {
    const atlassian = jiraApi();
    atlassian.status.mockResolvedValue({ connections: [{ ...jira, product: "confluence" }] });
    const stores = createTestStores({ atlassian });
    stores.shell.nodes.work = { ...stores.shell.nodes["node-local"]!, nodeId: "work", role: "node" };
    stores.firstSend.setNodeId("work");
    await mountApp(stores);
    const textarea = host.querySelector<HTMLTextAreaElement>('textarea[aria-label="Message to agent"]')!;
    typeAt(textarea, "Keep this draft");
    await openJira();
    await flushAll();
    expect(atlassian.status.mock.calls.map(args => args[0])).toEqual(["work", "work"]);
    expect(atlassian.lookupJiraIssues).not.toHaveBeenCalled();
    expect(document.querySelector('[data-testid="composer-suggestion-popup"]')).toBeNull();
    const panel = document.querySelector('[data-setting-field="nodes.atlassian"]');
    expect(panel?.classList.contains("highlighted")).toBe(true);
    expect(panel?.querySelector('section[aria-label="Jira"] form')).not.toBeNull();
    expect(panel?.querySelector('section[aria-label="Jira"]')?.textContent).toContain("Проверить и сохранить");
    expect(textarea.value).toBe("Keep this draft");

    delete stores.shell.nodes.work;
    await flushAll();
    expect(document.querySelector('[data-setting-field="nodes.atlassian"]')?.textContent).toContain("Узел недоступен");
    expect(document.querySelector('[data-setting-field="nodes.atlassian"] button')).toBeNull();
    expect(atlassian.status.mock.calls.map(args => args[0])).toEqual(["work", "work"]);
    document.querySelector<HTMLButtonElement>('[data-testid="settings-node-scope-node-local"]')!.click();
    await flushAll();
    expect(atlassian.status.mock.calls.at(-1)?.[0]).toBe("node-local");
    expect(textarea.value).toBe("Keep this draft");
  });

  it("loads current user's open Jira tasks on empty input, inserts only a link, and supports binding as session task", async () => {
    const atlassian = jiraApi();
    atlassian.status.mockResolvedValue({ connections: [{ ...jira, edition: "cloud", cloudId: "tenant" }] });
    atlassian.lookupJiraIssues
      .mockResolvedValueOnce({ issues: [{ ...issue, statusCategory: "indeterminate" }], truncated: false })
      .mockResolvedValueOnce({ issues: [issue], truncated: false })
      .mockResolvedValueOnce({ issues: [{ ...issue, description: "Info\nNext" }], truncated: false });
    const patchSession = vi.fn<ZavodApi["patchSession"]>().mockResolvedValue({
      id: "sess-1",
    });
    const stores = createTestStores({ atlassian, submitInput: vi.fn(), patchSession });
    activateSession(stores);
    await mountApp(stores);
    const textarea = host.querySelector<HTMLTextAreaElement>('textarea[aria-label="Message to agent"]')!;
    typeAt(textarea, "Before SELECT After");
    await flushAll();
    textarea.setSelectionRange(7, 13);
    await openJira();
    // Immediately loads current user's open issues on empty query.
    expect(atlassian.lookupJiraIssues.mock.calls[0].slice(0, 2)).toEqual([
      "node-local", { site: jira.baseUrl, cloudId: "tenant", query: "" },
    ]);
    expect(document.querySelector('[data-testid="composer-suggestion-popup"]')?.textContent).toContain("Мои открытые задачи");

    const input = await lookup("logs");
    expect(atlassian.lookupJiraIssues.mock.calls[1].slice(0, 2)).toEqual([
      "node-local", { site: jira.baseUrl, cloudId: "tenant", query: "logs" },
    ]);
    expect(textarea.value).toBe("Before SELECT After");
    pressKey(input, "ArrowDown");
    const match = document.activeElement as HTMLButtonElement;
    expect(match.textContent).toContain(issue.title);
    match.click();
    await flushAll();
    expect(atlassian.lookupJiraIssues.mock.calls[2][1].query).toBe("TEAM-7");
    expect(document.activeElement?.textContent).toBe("Вставить ссылку");
    // No markdown blockquote dump action; secondary action binds the issue as session task.
    const popup = document.querySelector('[data-testid="composer-suggestion-popup"]')!;
    expect(popup.textContent).not.toContain("С описанием");
    pressKey(document.activeElement!, "ArrowDown");
    const bindBtn = document.activeElement as HTMLButtonElement;
    expect(bindBtn.textContent?.trim()).toBe("Сделать задачей сессии");
    bindBtn.click();
    await flushAll();
    expect(patchSession).toHaveBeenCalledWith("node-local", "sess-1", {
      taskPatch: {
        task: { key: issue.key, title: issue.title, url: issue.url, source: "jira" },
      },
    });
    expect(stores.api.submitInput).not.toHaveBeenCalled();
  });

  it("inserts only the canonical URL for a Jira link and ignores a stale search", async () => {
    const atlassian = jiraApi();
    let respond!: (result: Schemas["JiraLookupResult"]) => void;
    atlassian.lookupJiraIssues
      .mockResolvedValueOnce({ issues: [], truncated: false })
      .mockReturnValueOnce(new Promise(resolve => { respond = resolve; }))
      .mockResolvedValueOnce({ issues: [{ ...issue, description: "" }], truncated: false });
    const stores = createTestStores({ atlassian });
    stores.firstSend.setNodeId("node-local");
    await mountApp(stores);
    await openJira();
    await lookup("first");
    await lookup(issue.url + "?source=board");
    expect(atlassian.lookupJiraIssues.mock.calls[1][2].aborted).toBe(true);
    respond({ issues: [{ ...issue, title: "Late reply" }], truncated: false });
    await flushAll();
    const picker = document.querySelector('[data-testid="composer-suggestion-popup"]')!;
    expect(picker.textContent).not.toContain("Late reply");
    expect(picker.textContent).toContain("нет описания");
    Array.from(picker.querySelectorAll("button")).find(b => b.textContent === "Вставить ссылку")!.click();
    await flushAll();
    expect(stores.firstSend.draft.text).toBe(issue.url);
  });

  it("does not open settings for a previous session when its Jira status arrives late", async () => {
    const atlassian = jiraApi();
    let reply!: (result: Schemas["AtlassianStatus"]) => void;
    atlassian.status.mockImplementation((_nodeId, signal) => {
      if (signal) {
        return new Promise((resolve) => {
          reply = resolve;
        });
      }
      // Keep background probe pending so JiraIssuePicker performs the status check.
      return new Promise(() => {});
    });
    const stores = createTestStores({ atlassian });
    activateSession(stores);
    await mountApp(stores);
    await openJira();
    activateSession(stores, [], { id: "sess-2" });
    await flushAll();
    const pickerCall = atlassian.status.mock.calls.find((args) => Boolean(args[1]));
    expect(pickerCall?.[1]?.aborted).toBe(true);
    reply({ connections: [] });
    await flushAll();
    expect(document.querySelector('[data-testid="settings-modal"]')).toBeNull();
    expect(document.querySelector('[data-testid="composer-suggestion-popup"]')).toBeNull();
  });

  it("retries a failed issue lookup and inserts its canonical URL", async () => {
    const atlassian = jiraApi();
    atlassian.lookupJiraIssues
      .mockResolvedValueOnce({ issues: [], truncated: false })
      .mockResolvedValueOnce({ issues: [issue], truncated: false })
      .mockRejectedValueOnce(new ApiError(503, "node_offline", "offline"))
      .mockResolvedValueOnce({ issues: [{ ...issue, description: "Start" }], truncated: true });
    const stores = createTestStores({ atlassian });
    stores.firstSend.setNodeId("node-local");
    await mountApp(stores);
    await openJira();
    const field = await lookup("logs");
    const pick = async (label: string) => {
      const buttons = document.querySelectorAll<HTMLButtonElement>('[data-testid="composer-suggestion-popup"] button');
      Array.from(buttons).find(button => button.textContent?.includes(label))!.click();
      await flushAll();
    };
    await pick(issue.title);
    expect(field.value).toBe("logs");
    await pick("Повторить");
    expect(atlassian.lookupJiraIssues.mock.calls.map(args => args[1].query)).toEqual(["", "logs", issue.key, issue.key]);
    await pick("Вставить ссылку");
    expect(stores.firstSend.draft.text).toBe(issue.url);
  });

  it("attaches and removes a first-class session task in DraftLaunchBar via Jira picker or manual fallback", async () => {
    const atlassian = jiraApi();
    atlassian.lookupJiraIssues.mockResolvedValue({ issues: [issue], truncated: false });
    const stores = createTestStores({ atlassian });
    stores.firstSend.setNodeId("node-local");
    await mountApp(stores);

    const taskBtn = host.querySelector<HTMLButtonElement>('[data-testid="draft-task"]')!;
    const projectsBtn = host.querySelector<HTMLButtonElement>('[data-testid="draft-projects"]')!;
    expect(
      taskBtn.compareDocumentPosition(projectsBtn) & Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy();
    expect(taskBtn.textContent).toContain("Задача");
    taskBtn.click();
    await flushAll();

    const popover = document.body.querySelector<HTMLElement>('[data-testid="session-task-popover"]')!;
    expect(popover).not.toBeNull();
    expect(popover.textContent).toContain("Мои открытые задачи");
    const row = Array.from(popover.querySelectorAll<HTMLButtonElement>("button")).find(b => b.textContent?.includes(issue.title))!;
    row.click();
    await flushAll();

    expect(stores.firstSend.draft.task).toEqual({
      key: issue.key,
      title: issue.title,
      url: issue.url,
      source: "jira",
    });
    expect(host.querySelector('[data-testid="draft-task"]')?.textContent).toContain("TEAM-7");
    host.querySelector<HTMLButtonElement>('[data-testid="draft-task-remove"]')!.click();
    await flushAll();
    expect(stores.firstSend.draft.task).toBeNull();
  });

  it("routes disconnected Jira directly to auto-expanded settings from the draft bar and session header, and prefers explicit session.task over the branch", async () => {
    const atlassian = jiraApi();
    atlassian.status.mockResolvedValue({ connections: [] });
    const stores = createTestStores({ atlassian });
    stores.firstSend.setNodeId("node-local");
    const layout = await mountApp(stores);

    const draftTaskBtn = host.querySelector<HTMLButtonElement>('[data-testid="draft-task"]')!;
    expect(draftTaskBtn.textContent).toContain("Подключить Jira");
    draftTaskBtn.click();
    await flushAll();
    expect(document.body.querySelector('[data-testid="session-task-popover"]')).toBeNull();
    expect(document.querySelector('[data-setting-field="nodes.atlassian"] section[aria-label="Jira"] form')).not.toBeNull();

    document.querySelector<HTMLButtonElement>('button[aria-label="Закрыть настройки"]')!.click();
    await flushAll();

    // The header uses the same node-specific settings route as the draft.
    activateSession(stores, [], { task: undefined });
    await flushAll();
    expect(host.querySelector('[data-testid="workspace-task-attach"]')).toBeNull();
    host.querySelector<HTMLButtonElement>('[data-testid="header-task-attach"]')!.click();
    await flushAll();
    expect(document.body.querySelector('[data-testid="session-task-popover"]')).toBeNull();
    expect(document.querySelector('[data-setting-field="nodes.atlassian"] section[aria-label="Jira"] form')).not.toBeNull();

    document.querySelector<HTMLButtonElement>('button[aria-label="Закрыть настройки"]')!.click();
    await flushAll();

    // Active session header prefers explicit session.task over project agentKitTaskRef.
    activateSession(stores, [], {
      task: { key: "EXPLICIT-9", title: "Explicit task", source: "jira" },
    });
    stores.session.projects = [
      { name: "repo", canonicalPath: "/work/repo", kind: "worktree", agentKitTaskRef: "BRANCH-1", addedAt: "2026-12-06T00:00:00Z" },
    ];
    await flushAll();
    expect(host.querySelector('[data-testid="work-task-card"]')).toBeNull();
    const badge = host.querySelector('[data-testid="header-task-badge"]');
    expect(badge?.textContent?.trim()).toBe("EXPLICIT-9");
    expect(badge?.closest('[role="group"]')?.getAttribute("aria-label")).toContain("Jira");
    expect(badge?.querySelector("svg")).not.toBeNull();
    expect(badge?.hasAttribute("href")).toBe(false);
    layout.closeRight();
    await flushAll();
    expect(host.querySelector('[data-testid="header-task-badge"]')).toBe(badge);
    layout.openRight();
    await flushAll();
    expect(host.querySelector('[data-testid="header-task-badge"]')).toBe(badge);
  });

  it("closes the + popup on outside click and offers process restart in session header and after connecting Jira", async () => {
    const atlassian = jiraApi();
    atlassian.status.mockResolvedValue({ connections: [] });
    atlassian.connect.mockResolvedValue({ connections: [jira] });
    const restartSession = vi.fn().mockResolvedValue({ ok: true });
    const stores = createTestStores({ atlassian, restartSession });
    activateSession(stores, [], { id: "sess-1" });
    await mountApp(stores);

    // Clicking + opens material popup; clicking outside closes it cleanly.
    host.querySelector<HTMLButtonElement>('[data-testid="composer-add"]')!.click();
    await flushAll();
    expect(document.body.querySelector('[data-testid="composer-suggestion-popup"]')).not.toBeNull();

    // Wait past bits-ui DismissibleLayer 1ms registration delay and dispatch outside pointerdown.
    await new Promise((r) => setTimeout(r, 20));
    const down = new MouseEvent("pointerdown", {
      bubbles: true,
      cancelable: true,
      clientX: 10,
      clientY: 10,
    });
    Object.defineProperty(down, "pointerType", { value: "mouse" });
    document.body.dispatchEvent(down);
    await new Promise((r) => setTimeout(r, 25));
    await flushAll();
    expect(document.body.querySelector('[data-testid="composer-suggestion-popup"]')).toBeNull();

    // Clicking into the textarea while + is open closes the popup without stealing focus back to +.
    host.querySelector<HTMLButtonElement>('[data-testid="composer-add"]')!.click();
    await flushAll();
    expect(document.body.querySelector('[data-testid="composer-suggestion-popup"]')).not.toBeNull();
    const textarea = host.querySelector<HTMLTextAreaElement>('textarea[aria-label="Message to agent"]')!;
    await new Promise((r) => setTimeout(r, 20));
    textarea.focus();
    const taDown = new MouseEvent("pointerdown", {
      bubbles: true,
      cancelable: true,
      clientX: 10,
      clientY: 10,
    });
    Object.defineProperty(taDown, "pointerType", { value: "mouse" });
    textarea.dispatchEvent(taDown);
    await new Promise((r) => setTimeout(r, 25));
    await flushAll();
    expect(document.body.querySelector('[data-testid="composer-suggestion-popup"]')).toBeNull();
    expect(document.activeElement).toBe(textarea);

    // Session header title popover exposes "Перезапустить процесс".
    host.querySelector<HTMLButtonElement>('[data-testid="session-title-menu-trigger"]')!.click();
    await flushAll();
    const headerRestartBtn = document.body.querySelector<HTMLButtonElement>('[data-testid="session-header-restart-btn"]')!;
    expect(headerRestartBtn).not.toBeNull();
    headerRestartBtn.click();
    await flushAll();
    expect(restartSession).toHaveBeenCalledTimes(1);

    // Connecting Jira while an active session is open shows the one-shot restart banner.
    host.querySelector<HTMLButtonElement>('[data-testid="header-task-attach"]')!.click();
    await flushAll();
    const form = document.querySelector<HTMLFormElement>('[data-setting-field="nodes.atlassian"] section[aria-label="Jira"] form')!;
    const dcRadio = form.querySelector<HTMLInputElement>('input[type="radio"][value="datacenter"]')!;
    dcRadio.click();
    await flushAll();
    const urlInput = form.querySelector<HTMLInputElement>('input[type="url"]')!;
    urlInput.value = "https://jira.example.org";
    urlInput.dispatchEvent(new Event("input", { bubbles: true }));
    const tokenInput = form.querySelector<HTMLInputElement>('input[type="password"]')!;
    tokenInput.value = "pat-123";
    tokenInput.dispatchEvent(new Event("input", { bubbles: true }));
    form.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
    await flushAll();
    document.querySelector<HTMLButtonElement>('button[aria-label="Закрыть настройки"]')!.click();
    await flushAll();

    const banner = host.querySelector('[data-testid="integration-restart-banner"]');
    expect(banner).not.toBeNull();
    banner!.querySelector<HTMLButtonElement>('[data-testid="status-banner-restart-btn"]')!.click();
    await flushAll();
    expect(host.querySelector('[data-testid="integration-restart-banner"]')).toBeNull();
  });

  it("opens a linked task directly and detaches it without a Jira lookup before picking another task", async () => {
    const atlassian = jiraApi();
    const task = { key: issue.key, title: issue.title, url: issue.url, source: "jira" } as const;
    const patchSession = vi.fn<ZavodApi["patchSession"]>().mockResolvedValue({
      id: "sess-1",
      seq: 2,
      nodeEpoch: "epoch-local",
    });
    const stores = createTestStores({ atlassian, patchSession });
    activateSession(stores, [], { task });
    await mountApp(stores);
    const badge = () => host.querySelector<HTMLAnchorElement>('[data-testid="header-task-badge"]');
    const detach = () => host.querySelector<HTMLButtonElement>('[data-testid="header-task-remove"]');
    expect(host.querySelector('[data-testid="work-task-card"]')).toBeNull();
    expect(host.querySelector('[data-testid="workspace-task-attach"]')).toBeNull();
    expect(badge()?.href).toBe(issue.url);
    expect(badge()?.target).toBe("_blank");
    expect(badge()?.rel).toContain("noopener");
    expect(badge()?.contains(detach())).toBe(false);
    expect(badge()?.getAttribute("aria-label")).toContain("Jira");
    expect(detach()?.getAttribute("aria-label")).toContain("Отвязать");
    detach()!.click();
    await flushAll();
    expect(patchSession).toHaveBeenCalledExactlyOnceWith("node-local", "sess-1", { taskPatch: {} });
    expect(atlassian.lookupJiraIssues).not.toHaveBeenCalled();
    expect(document.querySelector('[data-testid="session-task-popover"]')).toBeNull();

    // A delayed sidebar summary must not restore a cleared binding in the header.
    stores.shell.sessionsByNode["node-local"][0].task = task;
    stores.session.session = { ...stores.session.session!, task: undefined };
    await flushAll();
    expect(badge()).toBeNull();
    expect(detach()).toBeNull();
    atlassian.lookupJiraIssues.mockResolvedValue({ issues: [issue], truncated: false });
    host.querySelector<HTMLButtonElement>('[data-testid="header-task-attach"]')!.click();
    await flushAll();
    const picker = document.querySelector('[data-testid="session-task-popover"]')!;
    const row = Array.from(picker.querySelectorAll("button")).find(b => b.textContent?.includes(issue.title));
    row!.click();
    await flushAll();
    expect(patchSession).toHaveBeenLastCalledWith("node-local", "sess-1", { taskPatch: { task } });
  });

  it("moves task management into the session title menu on phone widths while keeping the task key in the subtitle", async () => {
    const atlassian = jiraApi();
    const task = { key: issue.key, title: issue.title, url: issue.url, source: "jira" } as const;
    const patchSession = vi.fn<ZavodApi["patchSession"]>().mockResolvedValue({
      id: "sess-1",
      seq: 2,
      nodeEpoch: "epoch-local",
    });
    const stores = createTestStores({ atlassian, patchSession });
    activateSession(stores, [], { task });
    const layout = await mountApp(stores);

    layout.setViewportWidth(390);
    await flushAll();

    // Phone header keeps only 3 slots (menu, title+subtitle, details): no top-bar task chip or attach button.
    expect(host.querySelector('[data-testid="header-task-badge"]')).toBeNull();
    expect(host.querySelector('[data-testid="header-task-remove"]')).toBeNull();
    expect(host.querySelector('[data-testid="header-task-attach"]')).toBeNull();
    const titleTrigger = host.querySelector<HTMLButtonElement>('[data-testid="session-title-menu-trigger"]')!;
    expect(titleTrigger.querySelector('[data-testid="header-mobile-task-key"]')?.textContent?.trim()).toBe(issue.key);
    expect(titleTrigger.querySelector('[data-testid="header-node-badge"]')).not.toBeNull();

    // Tapping title opens the menu with link, title, detach, and change actions.
    titleTrigger.click();
    await flushAll();
    const menu = () => document.body.querySelector<HTMLElement>('[data-testid="session-title-menu"]');
    const taskLink = menu()?.querySelector<HTMLAnchorElement>('[data-testid="session-header-task-link"]');
    expect(taskLink?.href).toBe(issue.url);
    expect(taskLink?.target).toBe("_blank");
    expect(taskLink?.rel).toContain("noopener");
    expect(menu()?.querySelector('[data-testid="session-header-task-title"]')?.textContent?.trim()).toBe(issue.title);

    // Offline read-only session still allows reading and opening the task link, while blocking detach/change.
    stores.session.subscriptionError = "node_offline";
    await flushAll();
    expect(menu()?.querySelector<HTMLAnchorElement>('[data-testid="session-header-task-link"]')?.href).toBe(issue.url);
    expect(menu()?.querySelector<HTMLButtonElement>('[data-testid="session-header-task-detach"]')?.disabled).toBe(true);
    expect(menu()?.querySelector('[data-testid="session-header-task-change"]')).toBeNull();

    // Restore connectivity and detach without triggering a Jira lookup.
    stores.session.subscriptionError = null;
    await flushAll();
    menu()?.querySelector<HTMLButtonElement>('[data-testid="session-header-task-detach"]')!.click();
    await flushAll();
    expect(patchSession).toHaveBeenCalledExactlyOnceWith("node-local", "sess-1", { taskPatch: {} });
    expect(atlassian.lookupJiraIssues).not.toHaveBeenCalled();

    // Simulate cleared session.task while sidebar summary still lags behind.
    stores.shell.sessionsByNode["node-local"][0].task = task;
    stores.session.session = { ...stores.session.session!, task: undefined };
    await flushAll();
    expect(titleTrigger.querySelector('[data-testid="header-mobile-task-key"]')).toBeNull();

    // Attach from inside the same menu opens the inline Jira picker (no nested popover) and closes on selection.
    atlassian.lookupJiraIssues.mockResolvedValue({ issues: [issue], truncated: false });
    menu()?.querySelector<HTMLButtonElement>('[data-testid="session-header-task-attach"]')!.click();
    await flushAll();
    const inlinePicker = menu()?.querySelector('[data-testid="session-header-task-picker"]');
    expect(inlinePicker).not.toBeNull();
    expect(document.querySelector('[data-testid="session-task-popover"]')).toBeNull();

    // Losing connectivity while the inline picker is open returns to the main menu with disabled attach action.
    stores.session.subscriptionError = "node_offline";
    await flushAll();
    expect(menu()?.querySelector('[data-testid="session-header-task-picker"]')).toBeNull();
    expect(menu()?.querySelector<HTMLButtonElement>('[data-testid="session-header-task-attach"]')?.disabled).toBe(true);

    // Reconnecting lets the user reopen the inline picker and select the task.
    stores.session.subscriptionError = null;
    await flushAll();
    menu()?.querySelector<HTMLButtonElement>('[data-testid="session-header-task-attach"]')!.click();
    await flushAll();
    const reopenedPicker = menu()?.querySelector('[data-testid="session-header-task-picker"]');
    expect(reopenedPicker).not.toBeNull();
    const row = Array.from(reopenedPicker!.querySelectorAll("button")).find((b) =>
      b.textContent?.includes(issue.title),
    );
    row!.click();
    await flushAll();
    expect(patchSession).toHaveBeenLastCalledWith("node-local", "sess-1", { taskPatch: { task } });
    expect(menu()).toBeNull();

    // Unsafe URLs render as plain text instead of an anchor in the mobile menu.
    activateSession(stores, [], { id: "safe-sess", task: { key: "SAFE-1", url: "javascript:alert(1)" } });
    await flushAll();
    host.querySelector<HTMLButtonElement>('[data-testid="session-title-menu-trigger"]')!.click();
    await flushAll();
    const safeLink = menu()?.querySelector('[data-testid="session-header-task-link"]');
    expect(safeLink?.tagName).toBe("SPAN");
    expect(safeLink?.textContent?.trim()).toBe("SAFE-1");
  });

  it("surfaces mobile menu detach errors and routes disconnected Jira to settings on phone widths", async () => {
    const atlassian = jiraApi();
    atlassian.status.mockResolvedValue({ connections: [] });
    const patchSession = vi.fn<ZavodApi["patchSession"]>().mockRejectedValue(new Error("Detach failed"));
    const stores = createTestStores({ atlassian, patchSession });
    activateSession(stores, [], { task: { key: issue.key, url: issue.url, source: "jira" } });
    const layout = await mountApp(stores);

    layout.setViewportWidth(360);
    await flushAll();

    host.querySelector<HTMLButtonElement>('[data-testid="session-title-menu-trigger"]')!.click();
    await flushAll();
    const menu = () => document.body.querySelector<HTMLElement>('[data-testid="session-title-menu"]');
    const detachBtn = menu()!.querySelector<HTMLButtonElement>('[data-testid="session-header-task-detach"]')!;
    detachBtn.click();
    detachBtn.click();
    await flushAll();
    expect(patchSession).toHaveBeenCalledTimes(1);
    expect(menu()?.querySelector('[role="alert"]')?.textContent).toContain("Detach failed");
    expect(menu()?.querySelector<HTMLAnchorElement>('[data-testid="session-header-task-link"]')?.href).toBe(issue.url);

    // Without a task and with Jira disconnected, tapping the attach item opens Jira settings directly.
    stores.session.session = { ...stores.session.session!, task: undefined };
    await flushAll();
    const attachBtn = menu()!.querySelector<HTMLButtonElement>('[data-testid="session-header-task-attach"]')!;
    expect(attachBtn.textContent).toContain("Подключить Jira");
    attachBtn.click();
    await flushAll();
    expect(menu()).toBeNull();
    expect(document.querySelector('[data-setting-field="nodes.atlassian"] section[aria-label="Jira"] form')).not.toBeNull();
  });

  it("keeps the link on detach failure, prevents duplicate submissions and respects read-only sessions", async () => {
    const api = vi.fn<ZavodApi["patchSession"]>().mockRejectedValue(new Error("Detach failed"));
    const stores = createTestStores({ atlassian: jiraApi(), patchSession: api });
    activateSession(stores, [], { task: { key: issue.key, url: issue.url, source: "jira" } });
    await mountApp(stores);
    const remove = host.querySelector<HTMLButtonElement>('[data-testid="header-task-remove"]')!;
    const header = host.querySelector('[data-testid="center-header"]')!;
    remove.click();
    remove.click();
    await flushAll();
    expect(api).toHaveBeenCalledTimes(1);
    expect(header.querySelector('[role="alert"]')?.textContent).toContain("Detach failed");
    stores.session.subscriptionError = "node_offline";
    await flushAll();
    expect(remove.disabled).toBe(true);
    expect(header.querySelector("a")?.href).toBe(issue.url);
    activateSession(stores, [], { id: "another", task: { key: "SAFE-1", url: "javascript:alert(1)" } });
    await flushAll();
    expect(header.querySelector('[role="alert"]')).toBeNull();
    expect(header.querySelector("a")).toBeNull();
    expect(header.querySelector('[data-testid="header-task-badge"]')?.textContent).toContain("SAFE-1");
  });

  it("surfaces Composer session task patch failures and hides task binding when read-only", async () => {
    const atlassian = jiraApi();
    atlassian.lookupJiraIssues
      .mockResolvedValueOnce({ issues: [issue], truncated: false })
      .mockResolvedValueOnce({ issues: [{ ...issue, description: "Full details" }], truncated: false })
      .mockResolvedValueOnce({ issues: [issue], truncated: false })
      .mockResolvedValueOnce({ issues: [{ ...issue, description: "Full details" }], truncated: false });
    const patchSession = vi.fn<ZavodApi["patchSession"]>().mockRejectedValue(
      new ApiError(500, "internal_error", "patch failed"),
    );
    const stores = createTestStores({ atlassian, patchSession });
    activateSession(stores, [], { id: "sess-1" });
    await mountApp(stores);

    // Writable session: clicking "Сделать задачей сессии" calls patchSession and surfaces failure cleanly.
    await openJira();
    const pick = async (label: string) => {
      const buttons = document.querySelectorAll<HTMLButtonElement>('[data-testid="composer-suggestion-popup"] button');
      Array.from(buttons).find((b) => b.textContent?.includes(label))!.click();
      await flushAll();
    };
    await pick(issue.title);
    await pick("Сделать задачей сессии");
    expect(patchSession).toHaveBeenCalledWith("node-local", "sess-1", {
      taskPatch: {
        task: { key: issue.key, title: issue.title, url: issue.url, source: "jira" },
      },
    });
    expect(host.querySelector('[data-testid="composer-footer"]')?.textContent).toContain("patch failed");

    // Read-only session (offline node): "Сделать задачей сессии" is hidden.
    stores.session.subscriptionError = "node_offline";
    await flushAll();
    await openJira();
    await pick(issue.title);
    const popupButtons = Array.from(
      document.querySelectorAll<HTMLButtonElement>('[data-testid="composer-suggestion-popup"] button'),
    ).map((b) => b.textContent?.trim());
    expect(popupButtons).toContain("Вставить ссылку");
    expect(popupButtons).not.toContain("Сделать задачей сессии");
  });

  it("ignores stale Composer task patch completion after switching to another session", async () => {
    const atlassian = jiraApi();
    atlassian.lookupJiraIssues
      .mockResolvedValueOnce({ issues: [issue], truncated: false })
      .mockResolvedValueOnce({ issues: [{ ...issue, description: "Full details" }], truncated: false });
    let resolvePatch!: (res: { id: string; seq: number; nodeEpoch: string }) => void;
    const patchSession = vi.fn<ZavodApi["patchSession"]>(
      () => new Promise((resolve) => { resolvePatch = resolve; }),
    );
    const stores = createTestStores({ atlassian, patchSession });
    activateSession(stores, [], { id: "sess-1" });
    await mountApp(stores);

    await openJira();
    const pick = async (label: string) => {
      const buttons = document.querySelectorAll<HTMLButtonElement>('[data-testid="composer-suggestion-popup"] button');
      Array.from(buttons).find((b) => b.textContent?.includes(label))!.click();
      await flushAll();
    };
    await pick(issue.title);
    await pick("Сделать задачей сессии");
    expect(patchSession).toHaveBeenCalledTimes(1);

    // Switch to sess-2 while sess-1's patchSession is still in flight.
    activateSession(stores, [], { id: "sess-2" });
    await flushAll();
    resolvePatch({ id: "sess-1", seq: 2, nodeEpoch: "epoch-local" });
    await flushAll();

    // runActiveRequest returns null for the stale request, and sess-2 must NOT receive a false error notice.
    expect(host.querySelector('[data-testid="composer-footer"]')?.textContent).not.toContain("Не удалось прикрепить задачу к сессии");
  });

  it("does not suggest changing credentials when the node only supports Jira settings", async () => {
    const atlassian = jiraApi();
    atlassian.lookupJiraIssues.mockRejectedValue(new ApiError(400, "bad_request", 'unknown peer method "jira_issue_lookup"'));
    const stores = createTestStores({ atlassian });
    stores.firstSend.setNodeId("node-local");
    await mountApp(stores);
    await openJira();
    const field = await lookup("TEAM-7");
    expect(document.querySelector('[data-testid="settings-modal"]')).toBeNull();
    expect(document.querySelector('[data-testid="composer-suggestion-popup"] [role="alert"]')?.textContent).toContain("Обновите Завод");
    expect(field.value).toBe("TEAM-7");
  });

  it("keeps a failed Jira query editable and opens settings only if the connection is lost", async () => {
    const atlassian = jiraApi();
    atlassian.lookupJiraIssues
      .mockResolvedValueOnce({ issues: [], truncated: false })
      .mockRejectedValueOnce(new ApiError(404, "not_found", "not found"))
      .mockRejectedValue(new ApiError(409, "conflict", "conflict"));
    const stores = createTestStores({ atlassian });
    stores.firstSend.setNodeId("node-local");
    await mountApp(stores);
    await openJira();
    const field = await lookup("TEAM-1");
    expect(field.value).toBe("TEAM-1");
    expect(document.querySelector('[data-testid="composer-suggestion-popup"] [role="alert"]')?.textContent).toContain("недоступна");
    expect(document.querySelector('[data-testid="settings-modal"]')).toBeNull();
    const warning = () => document.querySelector('[data-setting-field="nodes.atlassian"] [role="alert"]');
    await lookup("TEAM-7");
    await flushAll();
    expect(warning()?.textContent).toContain("актуальный токен");

    // Reopening the same node must show the login hint again (now triggered on initial open lookup).
    document.querySelector<HTMLButtonElement>('button[aria-label="Закрыть настройки"]')!.click();
    await flushAll();
    await openJira();
    await flushAll();
    expect(warning()?.textContent).toContain("актуальный токен");
    expect(stores.firstSend.draft.text).toBe("");
  });

  it("supports + and @ material picker with keyboard navigation in draft and session without silently attaching projects", async () => {
    const attachProject = vi.fn<ZavodApi["attachProject"]>();
    const stores = createTestStores({ attachProject });
    stores.firstSend.setNodeId("node-local");
    stores.firstSend.setProjectPaths(["/work/alpha", "/work/beta"]);
    const layout = await mountApp(stores);

    const textarea = host.querySelector<HTMLTextAreaElement>(
      'textarea[aria-label="Message to agent"]',
    )!;
    const addBtn = host.querySelector<HTMLButtonElement>('[data-testid="composer-add"]')!;
    const composerRegion = host.querySelector<HTMLElement>('[data-testid="composer-region"]')!;
    const popupEl = () =>
      document.body.querySelector<HTMLElement>('[data-testid="composer-suggestion-popup"]');

    // Clicking + opens shared material picker in a portal outside composer-region and restores focus on Esc
    addBtn.click();
    await flushAll();
    expect(popupEl()).not.toBeNull();
    expect(composerRegion.contains(popupEl()!)).toBe(false);
    expect(popupEl()!.textContent).toContain("Файл из проекта");
    expect(popupEl()!.textContent).toContain("Файл с устройства");
    expect(popupEl()!.textContent).toContain("Задача Jira");
    expect(popupEl()!.textContent).toContain("Ссылка на MR или PR");
    Array.from(popupEl()!.querySelectorAll("button"))
      .find((b) => b.textContent?.includes("Файл из проекта"))!
      .click();
    await flushAll();
    expect(popupEl()!.textContent).toContain("/work/alpha");

    pressKey(addBtn, "Escape");
    await flushAll();
    expect(popupEl()).toBeNull();
    expect(document.activeElement).toBe(addBtn);

    // Typing @ opens popup, empty query hides it, editing brings it back, ArrowDown+Enter inserts backtick path
    textarea.focus();
    typeAt(textarea, "Check @zzz");
    await flushAll();
    expect(popupEl()).toBeNull();

    typeAt(textarea, "Check @");
    await flushAll();
    expect(popupEl()).not.toBeNull();

    pressKey(textarea, "ArrowDown");
    await flushAll();
    pressKey(textarea, "Enter");
    await flushAll();
    expect(textarea.value).toBe("Check `/work/beta`");
    expect(popupEl()).toBeNull();
    expect(stores.firstSend.draft.projectPaths).toEqual(["/work/alpha", "/work/beta"]);

    // Session mode: shows real attached projects + session upload explanation; @ + Tab inserts path without attachProject
    activateSession(stores, []);
    stores.session.projects = [
      {
        name: "backend",
        canonicalPath: "/srv/backend",
        kind: "repo",
        addedAt: "2026-12-06T00:00:00Z",
      },
    ];
    await flushAll();

    addBtn.click();
    await flushAll();
    expect(popupEl()).not.toBeNull();
    expect(composerRegion.contains(popupEl()!)).toBe(false);
    expect(popupEl()!.textContent).toContain("Файл из проекта");
    Array.from(popupEl()!.querySelectorAll("button"))
      .find((b) => b.textContent?.includes("Файл из проекта"))!
      .click();
    await flushAll();
    expect(popupEl()!.textContent).toContain("/srv/backend");
    addBtn.click();
    await flushAll();

    textarea.focus();
    typeAt(textarea, "Read @back now", 10);
    await flushAll();
    pressKey(textarea, "Tab");
    await flushAll();
    expect(textarea.value).toBe("Read `/srv/backend` now");
    expect(attachProject).not.toHaveBeenCalled();

    // Touch phone layout: Enter does not apply @ suggestion and + keeps 44x44 touch target
    cleanups.push(setTouchPhoneMedia());
    layout.setViewportWidth(360);
    await flushAll();
    expect(addBtn.className).toContain("h-11");
    typeAt(textarea, "@back");
    await flushAll();
    pressKey(textarea, "Enter");
    await flushAll();
    expect(textarea.value).toBe("@back");
  });

  it("preserves plain text paste, ingests pasted/dropped files before node catalog loads, and previews SVG safely without object URL leaks", async () => {
    const urlStub = stubObjectUrl("blob:test-img");
    cleanups.push(urlStub.restore);

    const stores = createTestStores();
    stores.shell.localNodeId = null;
    stores.shell.nodes = {};
    const layout = await mountApp(stores);

    const textarea = host.querySelector<HTMLTextAreaElement>(
      'textarea[aria-label="Message to agent"]',
    )!;
    const fieldBox = host.querySelector<HTMLElement>('[data-testid="composer-field-box"]')!;

    // Ordinary text paste without files must NOT be intercepted
    expect(dispatchPaste(textarea, { text: "plain clipboard text" }).defaultPrevented).toBe(false);
    expect(stores.firstSend.files).toHaveLength(0);

    // Paste with both text and file preserves text and ingests file before catalog loads
    const svgFile = new File(['<svg><script>alert(1)</script></svg>'], "diagram.svg", {
      type: "image/svg+xml",
    });
    expect(dispatchPaste(textarea, { files: [svgFile], text: "keep me" }).defaultPrevented).toBe(
      false,
    );
    await flushAll();

    // Drop raster image before catalog loads -> both files queued in draft
    const pngFile = new File([new Uint8Array([137, 80, 78, 71])], "shot.png", {
      type: "image/png",
    });
    dispatchDrop(fieldBox, [pngFile]);
    await flushAll();
    expect(stores.firstSend.files).toHaveLength(2);

    // Preview SVG -> rendered strictly as plain text, never <img>
    const previewBtns = host.querySelectorAll<HTMLButtonElement>(
      '[data-testid="draft-file-preview-btn"]',
    );
    const closePreviewBtn = () =>
      document.body.querySelector<HTMLButtonElement>('button[aria-label="Закрыть просмотр файла"]')!;

    previewBtns[0].click();
    await vi.waitFor(() => {
      expect(
        document.body.querySelector('[data-testid="attachment-preview-text"]')?.textContent,
      ).toContain("<svg><script>");
    });
    expect(document.body.querySelector('[data-testid="attachment-preview-image"]')).toBeNull();
    closePreviewBtn().click();
    await vi.waitFor(() => {
      expect(document.body.querySelector('[data-testid="attachment-preview-modal"]')).toBeNull();
    });

    // Preview PNG -> thumbnail and modal each create an object URL; closing modal revokes its URL
    previewBtns[1].click();
    await vi.waitFor(() => {
      expect(
        document.body
          .querySelector<HTMLImageElement>('[data-testid="attachment-preview-image"]')
          ?.getAttribute("src"),
      ).toBe("blob:test-img");
    });
    expect(urlStub.createObjectURL).toHaveBeenCalledTimes(2);
    closePreviewBtn().click();
    await vi.waitFor(() => {
      expect(urlStub.revokeObjectURL).toHaveBeenCalledWith("blob:test-img");
    });

    // Once node catalog resolves, early files require explicit confirmation before sending
    const readyStores = createTestStores();
    stores.shell.localNodeId = "node-local";
    stores.shell.nodes = readyStores.shell.nodes;
    await flushAll();
    expect(
      Array.from(host.querySelectorAll<HTMLElement>('[data-testid="draft-file-row"]')).every(
        (row) => row.dataset.fileStatus === "needs_node_confirmation",
      ),
    ).toBe(true);

    // Phone 390px: draft attachment preview, remove, and preview modal close keep 44x44 touch targets
    layout.setViewportWidth(390);
    await flushAll();
    const phonePreviewBtn = host.querySelector<HTMLButtonElement>(
      '[data-testid="draft-file-preview-btn"]',
    )!;
    expect(phonePreviewBtn.className).toContain("min-h-[44px]");
    const phoneRemoveBtn = host.querySelector<HTMLButtonElement>(
      'button[aria-label^="Убрать "]',
    )!;
    expect(phoneRemoveBtn.className).toContain("h-11");
    expect(phoneRemoveBtn.className).toContain("w-11");

    phonePreviewBtn.click();
    await vi.waitFor(() => {
      expect(
        document.body.querySelector('[data-testid="attachment-preview-modal"]'),
      ).not.toBeNull();
    });
    expect(closePreviewBtn().className).toContain("h-11");
    expect(closePreviewBtn().className).toContain("w-11");
    closePreviewBtn().click();
    await flushAll();
  });

  it("uses idempotent PUT in sessions, isolates per-file errors and session switches, blocks incomplete send, and forbids unsafe retry on legacy nodes", async () => {
    let resolveDelayedA!: (ref: AttachmentRef) => void;
    const putSessionUpload = vi
      .fn<ZavodApi["putSessionUpload"]>()
      .mockRejectedValueOnce(new ApiError(413, "payload_too_large", "Too big"))
      .mockImplementationOnce(async (_n, _s, attachmentId, file) =>
        makeAttachmentRef(attachmentId, file.name),
      )
      .mockRejectedValueOnce(new ApiError(502, "peer_outcome_uncertain", "Tunnel dropped"))
      .mockImplementationOnce(
        () =>
          new Promise<AttachmentRef>((resolve) => {
            resolveDelayedA = resolve;
          }),
      );
    const getSessionUpload = vi.fn<ZavodApi["getSessionUpload"]>(
      async (_n, _s, attachmentId) => makeAttachmentRef(attachmentId, "uncertain.txt"),
    );
    const submitInput = vi.fn<ZavodApi["submitInput"]>(async (_n, _s, commandId, body) => ({
      commandId,
      mode: body.mode,
      accepted: true,
      replayed: false,
      deliveryState: "delivered",
    }));

    const stores = createTestStores({
      putSessionUpload,
      getSessionUpload,
      submitInput,
    });
    activateSession(stores, [], { id: "sess-A" });
    await mountApp(stores);

    const fieldBox = host.querySelector<HTMLElement>('[data-testid="composer-field-box"]')!;
    const sendBtn = () =>
      host.querySelector<HTMLButtonElement>('button[aria-label="Отправить сообщение"]')!;

    // Drop 2 files: first fails (413), second succeeds via PUT; Send stays blocked until failed file removed
    dispatchDrop(fieldBox, [
      new File(["big"], "huge.txt", { type: "text/plain" }),
      new File(["ok"], "good.txt", { type: "text/plain" }),
    ]);
    await flushAll();

    const rows = host.querySelectorAll<HTMLElement>('[data-testid="session-attachment-row"]');
    expect(rows).toHaveLength(2);
    expect(rows[0].dataset.uploadStatus).toBe("failed");
    expect(rows[0].textContent).toContain("Файл превышает допустимый размер");
    expect(rows[1].dataset.uploadStatus).toBe("accepted");
    expect(sendBtn().disabled).toBe(true);

    // Remove only the failed file -> good.txt remains and Send becomes enabled
    rows[0]
      .querySelector<HTMLButtonElement>('button[aria-label="Remove attachment huge.txt"]')!
      .click();
    await flushAll();
    expect(sendBtn().disabled).toBe(false);

    // Uncertain PUT on supporting node -> no automatic retry, Send blocked, manual reconcile via GET recovers it
    dispatchDrop(fieldBox, [new File(["maybe"], "uncertain.txt", { type: "text/plain" })]);
    await flushAll();
    expect(putSessionUpload).toHaveBeenCalledTimes(3);
    expect(sendBtn().disabled).toBe(true);
    const uncertainRow = host.querySelector<HTMLElement>(
      '[data-testid="session-attachment-row"][data-upload-status="uncertain"]',
    )!;
    Array.from(uncertainRow.querySelectorAll<HTMLButtonElement>("button"))
      .find((b) => b.textContent?.trim() === "Сверить")!
      .click();
    await flushAll();
    expect(getSessionUpload).toHaveBeenCalledTimes(1);
    expect(sendBtn().disabled).toBe(false);

    // Start an in-flight upload on sess-A, then switch to sess-B: sess-B is unblocked and late A result stays in A
    dispatchDrop(fieldBox, [new File(["slow"], "slow-a.txt", { type: "text/plain" })]);
    await flushAll();
    expect(sendBtn().disabled).toBe(true);

    activateSession(stores, [], { id: "sess-B" });
    await flushAll();
    expect(host.querySelector('[data-testid="session-attachments-list"]')).toBeNull();
    typeAt(
      host.querySelector<HTMLTextAreaElement>('textarea[aria-label="Message to agent"]')!,
      "Message for B",
    );
    await flushAll();
    expect(sendBtn().disabled).toBe(false);

    const slowUploadId = stores.composer.getDraft("node-local", "sess-A").uploads.at(-1)!.localId;
    resolveDelayedA(makeAttachmentRef(slowUploadId, "slow-a.txt"));
    await flushAll();
    expect(stores.composer.getDraft("node-local", "sess-B").uploads).toHaveLength(0);
    expect(stores.composer.getDraft("node-local", "sess-A").uploads.at(-1)?.status).toBe(
      "accepted",
    );
  });

  it("guards in-flight removal, warns on uncertain copy, and isolates late reconcile", async () => {
    let rejectUpload!: (err: unknown) => void;
    let resolveReconcile!: (ref: AttachmentRef) => void;
    const putSessionUpload = vi.fn<ZavodApi["putSessionUpload"]>(
      () => new Promise<AttachmentRef>((_r, reject) => { rejectUpload = reject; }),
    );
    const getSessionUpload = vi.fn<ZavodApi["getSessionUpload"]>(
      () => new Promise<AttachmentRef>((resolve) => { resolveReconcile = resolve; }),
    );
    const stores = createTestStores({ putSessionUpload, getSessionUpload });
    activateSession(stores, [], { id: "sess-A" });
    await mountApp(stores);

    dispatchDrop(
      host.querySelector<HTMLElement>('[data-testid="composer-field-box"]')!,
      [new File(["data"], "inflight.txt", { type: "text/plain" })],
    );
    await flushAll();

    const uploadId = stores.composer.getDraft("node-local", "sess-A").uploads[0].localId;
    const row = () => host.querySelector<HTMLElement>('[data-testid="session-attachment-row"]')!;
    const removeBtn = () =>
      host.querySelector<HTMLButtonElement>('button[aria-label="Remove attachment inflight.txt"]')!;
    const rowBtn = (text: string) =>
      Array.from(row().querySelectorAll<HTMLButtonElement>("button")).find(
        (b) => b.textContent?.trim() === text,
      )!;

    expect(removeBtn().disabled).toBe(true);
    stores.composer.removeUpload("node-local", "sess-A", uploadId);
    await flushAll();
    expect(stores.composer.getDraft("node-local", "sess-A").uploads).toHaveLength(1);

    rejectUpload(new ApiError(502, "peer_outcome_uncertain", "Tunnel dropped"));
    await flushAll();
    expect(row().dataset.uploadStatus).toBe("uncertain");
    expect(row().textContent).toContain("Копия файла могла остаться в сессии");

    rowBtn("Сверить").click();
    await flushAll();
    expect(rowBtn("Убрать").disabled).toBe(true);
    stores.composer.removeUpload("node-local", "sess-A", uploadId);
    expect(stores.composer.getDraft("node-local", "sess-A").uploads).toHaveLength(1);

    // Switch to sess-B while reconcile is in-flight; late response updates only sess-A.
    activateSession(stores, [], { id: "sess-B" });
    await flushAll();
    resolveReconcile(makeAttachmentRef(uploadId, "inflight.txt"));
    await flushAll();
    expect(stores.composer.getDraft("node-local", "sess-B").uploads).toHaveLength(0);
    expect(stores.composer.getDraft("node-local", "sess-A").uploads[0].status).toBe("accepted");

    activateSession(stores, [], { id: "sess-A" });
    await flushAll();
    expect(removeBtn().disabled).toBe(false);
    removeBtn().click();
    await flushAll();
    expect(stores.composer.getDraft("node-local", "sess-A").uploads).toHaveLength(0);
  });
});
