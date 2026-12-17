// @vitest-environment jsdom
import { flushSync, mount, unmount } from "svelte";
import { SvelteMap } from "svelte/reactivity";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type {
  AttachmentRef,
  Capabilities,
  NodeInfo,
  QueuedMessage,
  Session,
} from "../../gen/client.js";
import { ApiError, type ZavodApi } from "../../lib/api.js";
import type { FirstSendFile } from "../../lib/firstSendState.js";
import { sessionAddressKey } from "../../lib/sessionList.js";
import type { SessionUploadItem } from "../../lib/sessionUploads.js";
import { defaultSessionDraft } from "../../stores/composer.svelte.js";
import Composer from "../feed/Composer.svelte";
import ComposerModelMenu from "../feed/ComposerModelMenu.svelte";
import DraftFilesList from "../feed/DraftFilesList.svelte";
import DraftLaunchBar from "../feed/DraftLaunchBar.svelte";
import FeedQueueRow from "../feed/FeedQueueRow.svelte";
import SessionAttachmentsList from "../feed/SessionAttachmentsList.svelte";
import { createTestStores, flushAll } from "./shellFixtures.js";

function stubObjectUrls() {
  const urlObj = URL as unknown as Record<string, unknown>;
  const saved = (["createObjectURL", "revokeObjectURL"] as const).map((key) => ({
    key,
    hadOwn: Object.prototype.hasOwnProperty.call(URL, key),
    orig: urlObj[key],
  }));
  let seq = 0;
  const createObjectURL = vi.fn(() => `blob:thumb-${++seq}`);
  const revokeObjectURL = vi.fn();
  Object.defineProperty(URL, "createObjectURL", {
    configurable: true,
    writable: true,
    value: createObjectURL,
  });
  Object.defineProperty(URL, "revokeObjectURL", {
    configurable: true,
    writable: true,
    value: revokeObjectURL,
  });
  return {
    createObjectURL,
    revokeObjectURL,
    restore: () => {
      for (const { key, hadOwn, orig } of saved) {
        if (hadOwn) {
          Object.defineProperty(URL, key, {
            configurable: true,
            writable: true,
            value: orig,
          });
        } else {
          delete urlObj[key];
        }
      }
    },
  };
}

function makeQueuedMessage(overrides: Partial<QueuedMessage> = {}): QueuedMessage {
  return {
    id: "q-1",
    sessionId: "sess-1",
    position: 1,
    intakeCommandId: "cmd-q-1",
    version: 1,
    text: "Run follow-up verification after this turn",
    state: "queued",
    createdAt: "2026-12-10T00:00:01Z",
    updatedAt: "2026-12-10T00:00:01Z",
    ...overrides,
  };
}

function makeNode(nodeId: string, name: string, state: NodeInfo["state"] = "online"): NodeInfo {
  return {
    nodeId,
    name,
    role: "node",
    state,
    nodeEpoch: "epoch-1",
    supportsCommandIntake: true,
    capabilities: [],
  };
}

function pressKey(target: EventTarget, key: string): KeyboardEvent {
  const ev = new KeyboardEvent("keydown", {
    key,
    bubbles: true,
    cancelable: true,
  });
  target.dispatchEvent(ev);
  return ev;
}

describe("Queue bubbles, attachment thumbnails/tooltips, launch bar keyboard nav, and locked model picker", () => {
  let host: HTMLDivElement;
  let mounted: Array<ReturnType<typeof mount>>;
  let cleanups: Array<() => void>;

  beforeEach(() => {
    host = document.createElement("div");
    document.body.appendChild(host);
    mounted = [];
    cleanups = [];
  });

  afterEach(() => {
    while (mounted.length > 0) unmount(mounted.pop()!);
    while (cleanups.length > 0) cleanups.pop()!();
    host.remove();
    vi.restoreAllMocks();
  });

  it("renders FeedQueueRow as a right-aligned dashed user bubble with right-aligned actions and status notes below", () => {
    const onStartEdit = vi.fn();
    const onDelete = vi.fn();
    const onPromote = vi.fn();

    const queuedComp = mount(FeedQueueRow, {
      target: host,
      props: {
        addressKey: "node-local::sess-1",
        activeRootTurnId: "turn-1",
        message: makeQueuedMessage({ id: "q-queued", state: "queued" }),
        canWrite: true,
        writeDisabledReason: null,
        canPromote: true,
        isPhone: false,
        onStartEdit,
        onChangeEditText: vi.fn(),
        onSaveEdit: vi.fn(),
        onCancelEdit: vi.fn(),
        onRebaseEdit: vi.fn(),
        onDelete,
        onPromote,
      },
    });
    mounted.push(queuedComp);
    flushSync();

    const row = host.querySelector<HTMLElement>('[data-testid="feed-queue-row"]')!;
    expect(row.className).toContain("ml-auto");
    expect(row.className).toContain("max-w-[78%]");

    const bubble = row.querySelector<HTMLElement>('[data-queue-bubble="true"]')!;
    expect(bubble.className).toContain("rounded-[1.375rem]");
    expect(bubble.className).toContain("bg-[#293f37]");
    expect(bubble.className).toContain("border-dashed");
    expect(bubble.className).toContain("border-[rgba(240,236,224,0.46)]");

    const textEl = bubble.querySelector<HTMLElement>('[data-testid="queue-item-text"]')!;
    expect(textEl.className).toContain("text-[0.9375rem]");
    expect(textEl.className).toContain("leading-[1.55]");

    const actions = row.querySelector<HTMLElement>('[data-testid="queue-item-actions"]')!;
    expect(bubble.contains(actions)).toBe(false);
    expect(actions.className).toContain("justify-end");
    expect(actions.hasAttribute("data-always-visible")).toBe(false);

    const promoteBtn = actions.querySelector<HTMLButtonElement>('[data-testid="queue-promote-btn"]')!;
    const editBtn = actions.querySelector<HTMLButtonElement>('[data-testid="queue-edit-btn"]')!;
    const deleteBtn = actions.querySelector<HTMLButtonElement>('[data-testid="queue-delete-btn"]')!;
    expect(promoteBtn.textContent?.trim()).toBe("Уточнить сейчас");
    expect(editBtn.textContent?.trim()).toBe("Изменить");
    expect(deleteBtn.textContent?.trim()).toBe("Убрать");

    promoteBtn.click();
    editBtn.click();
    deleteBtn.click();
    expect(onPromote).toHaveBeenCalledTimes(1);
    expect(onStartEdit).toHaveBeenCalledTimes(1);
    expect(onDelete).toHaveBeenCalledTimes(1);

    // Paused item shows right-aligned status note below the dashed bubble, and phone touch targets stay >=44px
    const pausedHost = document.createElement("div");
    host.appendChild(pausedHost);
    const pausedComp = mount(FeedQueueRow, {
      target: pausedHost,
      props: {
        addressKey: "node-local::sess-1",
        activeRootTurnId: null,
        message: makeQueuedMessage({ id: "q-paused", state: "paused" }),
        canWrite: true,
        writeDisabledReason: null,
        canPromote: false,
        isPhone: true,
        onStartEdit: vi.fn(),
        onChangeEditText: vi.fn(),
        onSaveEdit: vi.fn(),
        onCancelEdit: vi.fn(),
        onRebaseEdit: vi.fn(),
        onDelete: vi.fn(),
        onPromote: vi.fn(),
      },
    });
    mounted.push(pausedComp);
    flushSync();

    const pausedStatus = pausedHost.querySelector<HTMLElement>('[data-testid="queue-item-status-note"]')!;
    expect(pausedStatus.textContent?.trim()).toBe("На паузе");
    expect(pausedStatus.className).toContain("text-right");
    expect(pausedStatus.className).toContain("text-[0.8125rem]");
    const phoneActions = pausedHost.querySelector<HTMLElement>('[data-testid="queue-item-actions"]')!;
    expect(phoneActions.getAttribute("data-always-visible")).toBe("true");
    const phoneEditBtn = pausedHost.querySelector<HTMLButtonElement>('[data-testid="queue-edit-btn"]')!;
    expect(phoneEditBtn.className).toContain("min-h-[44px]");
    expect(phoneEditBtn.className).toContain("is-compact");
  });

  it("renders raster image thumbnails with object URL cleanup, delegates preview via onPreviewFile, and omits native title= in DraftFilesList", () => {
    const urls = stubObjectUrls();
    cleanups.push(urls.restore);

    const stores = createTestStores();
    const firstSend = stores.firstSend;
    const pngFile = new File([new Uint8Array([137, 80, 78, 71])], "preview.png", {
      type: "image/png",
    });
    const svgFile = new File(["<svg></svg>"], "vector.svg", {
      type: "image/svg+xml",
    });
    const txtFile = new File(["hello"], "notes.txt", {
      type: "text/plain",
    });

    firstSend.addFiles([pngFile, svgFile, txtFile]);
    const files: FirstSendFile[] = [...firstSend.files];
    const onPreviewFile = vi.fn();

    const comp = mount(DraftFilesList, {
      target: host,
      props: {
        firstSend,
        files,
        isPhone: true,
        onPreviewFile,
      },
    });
    mounted.push(comp);
    flushSync();

    // No native title attributes anywhere in DraftFilesList
    expect(host.querySelector("[title]")).toBeNull();

    // Only the raster image creates an object URL and renders an <img> thumbnail
    expect(urls.createObjectURL).toHaveBeenCalledTimes(1);
    const rows = Array.from(host.querySelectorAll<HTMLElement>('[data-testid="draft-file-row"]'));
    expect(rows).toHaveLength(3);

    const thumb = rows[0].querySelector<HTMLImageElement>('[data-testid="draft-file-thumb"]')!;
    expect(thumb).not.toBeNull();
    expect(thumb.getAttribute("src")).toBe("blob:thumb-1");
    expect(thumb.className).toContain("w-10");
    expect(thumb.className).toContain("h-8");
    expect(thumb.className).toContain("object-cover");
    expect(rows[1].querySelector("img")).toBeNull();
    expect(rows[2].querySelector("img")).toBeNull();

    // Remove button has localized aria-label
    expect(
      rows[0].querySelector('button[aria-label="Убрать preview.png"]'),
    ).not.toBeNull();

    // Clicking the chip delegates to onPreviewFile and does not render a local <dialog>
    const previewBtn = rows[0].querySelector<HTMLButtonElement>('[data-testid="draft-file-preview-btn"]')!;
    expect(previewBtn.className).toContain("is-compact");
    previewBtn.click();
    flushSync();

    expect(onPreviewFile).toHaveBeenCalledWith(files[0], 0, previewBtn);
    expect(host.querySelector("dialog")).toBeNull();

    // Unmounting revokes all created object URLs
    unmount(mounted.pop()!);
    expect(urls.revokeObjectURL).toHaveBeenCalledWith("blob:thumb-1");
  });

  it("renders SessionAttachmentsList raster thumbnails via resolveAttachmentUrl, retries on URL change or reconnect, and falls back to blob offline", () => {
    const urls = stubObjectUrls();
    cleanups.push(urls.restore);

    const onPreview = vi.fn();
    const pngFile = new File([new Uint8Array([137, 80, 78, 71])], "screen.webp", {
      type: "image/webp",
    });
    const imgRef: AttachmentRef = {
      id: "att-img-1",
      name: "screen.webp",
      relativePath: "uploads/screen.webp",
      mimeType: "image/webp",
      sizeBytes: 4096,
      createdAt: "2026-12-10T00:00:00Z",
    };
    const logRef: AttachmentRef = {
      id: "att-log-2",
      name: "trace.log",
      relativePath: "uploads/trace.log",
      mimeType: "text/plain",
      sizeBytes: 512,
      createdAt: "2026-12-10T00:00:00Z",
    };

    const reactiveState = new SvelteMap<string, unknown>([
      ["online", true],
      [
        "uploads",
        [
          {
            localId: "up-1",
            file: pngFile,
            name: imgRef.name,
            sizeBytes: imgRef.sizeBytes,
            mimeType: imgRef.mimeType,
            status: "accepted",
            ref: imgRef,
            error: null,
            reconciling: false,
          },
          {
            localId: "up-2",
            file: null,
            name: logRef.name,
            sizeBytes: logRef.sizeBytes,
            mimeType: logRef.mimeType,
            status: "accepted",
            ref: logRef,
            error: null,
            reconciling: false,
          },
        ] as SessionUploadItem[],
      ],
    ]);

    const comp = mount(SessionAttachmentsList, {
      target: host,
      props: {
        get uploads() {
          return reactiveState.get("uploads") as SessionUploadItem[];
        },
        canWrite: true,
        isPhone: true,
        resolveAttachmentUrl: (att) =>
          reactiveState.get("online")
            ? `/api/nodes/n1/sessions/s1/uploads/${att.id}/content`
            : null,
        onPreview,
        onReconcile: vi.fn(),
        onRetry: vi.fn(),
        onReuploadAsNew: vi.fn(),
        onRemove: vi.fn(),
      },
    });
    mounted.push(comp);
    flushSync();

    // No native title attributes
    expect(host.querySelector("[title]")).toBeNull();

    const rows = Array.from(host.querySelectorAll<HTMLElement>('[data-testid="session-attachment-row"]'));
    expect(rows).toHaveLength(2);

    const imgThumb = rows[0].querySelector<HTMLImageElement>('[data-testid="session-attachment-thumb"]')!;
    expect(imgThumb).not.toBeNull();
    expect(imgThumb.getAttribute("src")).toBe("/api/nodes/n1/sessions/s1/uploads/att-img-1/content");
    expect(imgThumb.className).toContain("w-10");
    expect(imgThumb.className).toContain("h-8");
    expect(imgThumb.className).toContain("object-cover");

    // Non-image chip has no <img>
    expect(rows[1].querySelector("img")).toBeNull();

    // Clicking image chip invokes onPreview and includes is-compact on phone
    const previewBtn = rows[0].querySelector<HTMLButtonElement>('[data-testid="session-attachment-preview-btn"]')!;
    expect(previewBtn.className).toContain("is-compact");
    previewBtn.click();
    expect(onPreview).toHaveBeenCalledWith(
      (reactiveState.get("uploads") as SessionUploadItem[])[0],
      previewBtn,
    );

    // Broken remote image falls back cleanly without <img>
    imgThumb.dispatchEvent(new Event("error"));
    flushSync();
    expect(rows[0].querySelector('[data-testid="session-attachment-thumb"]')).toBeNull();

    // Going offline (resolveAttachmentUrl -> null) falls back to local blob thumbnail
    reactiveState.set("online", false);
    flushSync();
    const offlineThumb = rows[0].querySelector<HTMLImageElement>('[data-testid="session-attachment-thumb"]');
    expect(offlineThumb).not.toBeNull();
    expect(offlineThumb?.getAttribute("src")).toBe("blob:thumb-1");

    // Reconnecting retries loading the remote URL automatically instead of keeping it broken
    reactiveState.set("online", true);
    flushSync();
    const reconnectedThumb = rows[0].querySelector<HTMLImageElement>('[data-testid="session-attachment-thumb"]');
    expect(reconnectedThumb).not.toBeNull();
    expect(reconnectedThumb?.getAttribute("src")).toBe("/api/nodes/n1/sessions/s1/uploads/att-img-1/content");
  });

  it("gates Composer session attachment thumbnail URLs on wsConnected so local blob thumbnails render offline", () => {
    const urls = stubObjectUrls();
    cleanups.push(urls.restore);

    const stores = createTestStores();
    const session: Session = {
      id: "sess-offline",
      title: "Offline session",
      harness: "codex",
      workspaceDir: "/tmp/sess-offline",
      status: "idle",
      queuePaused: false,
      hasUncertain: false,
      sandboxRestartRequired: false,
      createdAt: "2026-12-10T00:00:00Z",
      updatedAt: "2026-12-10T00:00:00Z",
    };
    const imgFile = new File([new Uint8Array([137, 80, 78, 71])], "offline.png", {
      type: "image/png",
    });
    stores.composer.sessionDrafts[sessionAddressKey("node-1", session.id)] = {
      ...defaultSessionDraft(),
      uploads: [
        {
          localId: "up-offline",
          file: imgFile,
          name: "offline.png",
          sizeBytes: imgFile.size,
          mimeType: "image/png",
          status: "accepted",
          ref: {
            id: "att-offline-1",
            name: "offline.png",
            relativePath: "uploads/offline.png",
            mimeType: "image/png",
            sizeBytes: imgFile.size,
            createdAt: "2026-12-10T00:00:00Z",
          },
          error: null,
          reconciling: false,
        },
      ],
    };

    const comp = mount(Composer, {
      target: host,
      props: {
        mode: "session",
        nodeId: "node-1",
        session,
        sessionStore: stores.session,
        composer: stores.composer,
        firstSend: stores.firstSend,
        preferences: stores.preferences,
        nodes: [makeNode("node-1", "Node 1", "offline")],
        wsConnected: false,
        onOpenPeers: vi.fn(),
      },
    });
    mounted.push(comp);
    flushSync();

    const thumb = host.querySelector<HTMLImageElement>('[data-testid="session-attachment-thumb"]');
    expect(thumb).not.toBeNull();
    expect(thumb?.getAttribute("src")).toBe("blob:thumb-1");
  });

  it("selects just one base in a mixed launch and offers explicit remote continuation", async () => {
    const getProjectBranches = vi.fn(async (_node: string, path: string) => ({
      kind: "repo" as const, current: "main", upstream: "refs/remotes/origin/main",
      branches: ["refs/heads/main", "refs/remotes/origin/release",
        ...(path === "/cli" ? ["refs/heads/feat/export"] : [])],
      truncated: false,
    }));
    const stores = createTestStores({ getProjectBranches });
    const firstSend = stores.firstSend;
    firstSend.setNodeId("node-local");
    firstSend.setProjectPaths(["/api", "/web", "/cli"]);
    firstSend.setWorktreeBranch("feat/export");
    mounted.push(mount(DraftLaunchBar, {
      target: host,
      props: {
        firstSend, nodes: Object.values(stores.shell.nodes), isPhone: true,
        onOpenPeers: vi.fn(), onRetry: vi.fn(),
      },
    }));
    await flushAll();
    const trigger = host.querySelector<HTMLButtonElement>('[data-testid="draft-bases"]')!;
    expect(trigger.textContent).toContain("feat/export");
    expect(trigger.textContent).toContain("создать 2 · продолжить 1");
    firstSend.setText("Export");
    trigger.click();
    await flushAll();
    const row = (path: string) => document.querySelector<HTMLButtonElement>(`[data-path="${path}"]`)!;
    expect(row("/cli").disabled).toBe(true);
    row("/web").click();
    await flushAll();
    const search = document.querySelector<HTMLInputElement>('[aria-label="Поиск ветки"]')!;
    search.value = "release";
    search.dispatchEvent(new Event("input", { bubbles: true }));
    await flushAll();
    pressKey(search, "Enter");
    await flushAll();
    expect(firstSend.draft.baseByProject).toEqual({ "/web": "refs/remotes/origin/release" });
    expect(getProjectBranches).toHaveBeenCalledTimes(3);
    firstSend.preparationError = {
      path: "/api", reason: "remote_exists", ref: "refs/remotes/origin/feat/export", message: "failed",
    };
    await flushAll();
    const resume = Array.from(host.querySelectorAll("button"))
      .find((button) => button.textContent?.includes("Продолжить origin/feat/export"));
    resume!.click();
    await flushAll();
    expect(firstSend.draft.baseByProject["/api"]).toBe("refs/remotes/origin/feat/export");
    expect(firstSend.preparationError).toBeNull();
    firstSend.setWorktreeBranch("feat/export-v2");
    expect(firstSend.draft.baseByProject).toEqual({ "/web": "refs/remotes/origin/release" });
  });

  it("manages checkout git pull and worktree git fetch inside one popover, validates empty branch, and preserves pending bases", async () => {
    const getProjectBranches = vi.fn(async (_node: string, path: string) => ({
      kind: "repo" as const,
      current: path === "/api" ? "main" : "master",
      upstream: path === "/api" ? "refs/remotes/origin/main" : "refs/remotes/origin/master",
      branches: [
        path === "/api" ? "refs/heads/main" : "refs/heads/master",
        path === "/api" ? "refs/remotes/origin/main" : "refs/remotes/origin/master",
        "refs/remotes/origin/release",
      ],
      truncated: false,
    }));
    const stores = createTestStores({ getProjectBranches });
    const firstSend = stores.firstSend;
    firstSend.setNodeId("node-local");
    firstSend.setProjectPaths(["/api", "/web"]);
    firstSend.setSyncRepos(false, "checkout");
    firstSend.setSyncRepos(false, "worktree");

    mounted.push(mount(DraftLaunchBar, {
      target: host,
      props: {
        firstSend,
        nodes: Object.values(stores.shell.nodes),
        onOpenPeers: vi.fn(),
        onRetry: vi.fn(),
      },
    }));
    await flushAll();

    const trigger = host.querySelector<HTMLButtonElement>('[data-testid="draft-bases"]')!;
    expect(trigger.textContent).toContain("2 репо");
    trigger.click();
    await flushAll();

    // Checkout tab: toggle git pull --ff-only
    const checkoutSync = document.querySelector<HTMLButtonElement>('[data-testid="draft-git-sync-switch"]')!;
    expect(checkoutSync.textContent).toContain("git pull --ff-only");
    checkoutSync.click();
    await flushAll();
    expect(firstSend.syncCheckout).toBe(true);
    expect(firstSend.syncWorktree).toBe(false);
    expect(trigger.textContent).toContain("2/2");
    expect(trigger.textContent).toContain("pull");

    // Switch to Worktree tab: toggle git fetch independently without altering checkout pull
    document.querySelector<HTMLButtonElement>('[data-testid="draft-git-mode-worktree"]')!.click();
    await flushAll();
    const worktreeSync = document.querySelector<HTMLButtonElement>('[data-testid="draft-git-sync-switch"]')!;
    expect(worktreeSync.textContent).toContain("git fetch");
    worktreeSync.click();
    await flushAll();
    expect(firstSend.syncWorktree).toBe(true);
    expect(firstSend.syncCheckout).toBe(true);

    // Submitting with empty branch shows honest inline validation and keeps popover open
    document.querySelector<HTMLButtonElement>('[data-testid="draft-worktree-apply"]')!.click();
    await flushAll();
    expect(document.querySelector('[data-testid="draft-worktree-branch-error"]')?.textContent).toContain("Укажите имя ветки");
    expect(firstSend.draft.worktreeBranch).toBe("");

    // Pick a custom base BEFORE committing branch name -> preserved when applying worktree
    document.querySelector<HTMLButtonElement>('[data-path="/web"]')!.click();
    await flushAll();
    const search = document.querySelector<HTMLInputElement>('[aria-label="Поиск ветки"]')!;
    search.value = "release";
    search.dispatchEvent(new Event("input", { bubbles: true }));
    await flushAll();
    pressKey(search, "Enter");
    await flushAll();

    const branchInput = document.querySelector<HTMLInputElement>('[data-testid="draft-worktree-branch-input"]')!;
    branchInput.value = "feat/unified-git-popover";
    branchInput.dispatchEvent(new Event("input", { bubbles: true }));
    await flushAll();
    document.querySelector<HTMLButtonElement>('[data-testid="draft-worktree-apply"]')!.click();
    await flushAll();

    expect(firstSend.draft.worktreeBranch).toBe("feat/unified-git-popover");
    expect(firstSend.draft.baseByProject).toEqual({ "/web": "refs/remotes/origin/release" });
    expect(host.querySelector('[data-testid="draft-bases"]')?.textContent).toContain("feat/unified-git-popover");
    expect(host.querySelector('[data-testid="draft-bases"]')?.textContent).toContain("fetch");

    // Quick-clear × returns to checkout mode cleanly while keeping the SAME trigger DOM node (no detached popover anchor)
    const triggerBeforeClear = host.querySelector<HTMLButtonElement>('[data-testid="draft-bases"]')!;
    host.querySelector<HTMLButtonElement>('[data-testid="draft-worktree-branch-clear"]')!.click();
    await flushAll();
    expect(firstSend.draft.worktreeBranch).toBe("");
    const triggerAfterClear = host.querySelector<HTMLButtonElement>('[data-testid="draft-bases"]')!;
    expect(triggerAfterClear).toBe(triggerBeforeClear);
    expect(triggerAfterClear.textContent).toContain("pull");

    // Reopening after checkout <-> worktree transition still opens cleanly and preserves manual base on tab switch
    firstSend.setWorktreeBranch("feat/keep-bases");
    firstSend.setProjectBase("/web", "refs/remotes/origin/release");
    await flushAll();
    triggerAfterClear.click();
    await flushAll();
    expect(document.querySelector('[data-testid="draft-git-popover"]')).not.toBeNull();
    document.querySelector<HTMLButtonElement>('[data-testid="draft-git-mode-checkout"]')!.click();
    await flushAll();
    expect(firstSend.draft.worktreeBranch).toBe("");
    document.querySelector<HTMLButtonElement>('[data-testid="draft-git-mode-worktree"]')!.click();
    await flushAll();
    document.querySelector<HTMLButtonElement>('[data-testid="draft-worktree-apply"]')!.click();
    await flushAll();
    expect(firstSend.draft.worktreeBranch).toBe("feat/keep-bases");
    expect(firstSend.draft.baseByProject).toEqual({ "/web": "refs/remotes/origin/release" });
  });

  it("surfaces single-repo git pull skip state, deduplicates default branch in search, and keeps branch view open on refresh", async () => {
    let resolveReload: (() => void) | null = null;
    let callCount = 0;
    const getProjectBranches = vi.fn(async () => {
      callCount += 1;
      if (callCount === 2) {
        await new Promise<void>((resolve) => {
          resolveReload = resolve;
        });
      }
      return {
        kind: "repo" as const,
        current: "main",
        upstream: "refs/remotes/origin/main",
        branches: ["refs/heads/main", "refs/remotes/origin/main", "refs/heads/feat/extra"],
        truncated: false,
      };
    });
    const stores = createTestStores({ getProjectBranches });
    const firstSend = stores.firstSend;
    firstSend.setNodeId("node-local");
    firstSend.setProjectPaths(["/api"]);
    firstSend.setSyncRepos(true, "checkout");
    firstSend.setSyncRepos(true, "worktree");

    mounted.push(mount(DraftLaunchBar, {
      target: host,
      props: {
        firstSend,
        nodes: Object.values(stores.shell.nodes),
        onOpenPeers: vi.fn(),
        onRetry: vi.fn(),
      },
    }));
    await flushAll();

    // Simulate preparation failure -> user clicks "Пропустить git pull" for the sole repo
    firstSend.preparationError = { path: "/api", reason: "dirty", message: "dirty" };
    await flushAll();
    const skipBtn = Array.from(host.querySelectorAll("button")).find((b) =>
      b.textContent?.includes("Пропустить git pull"),
    )!;
    skipBtn.click();
    await flushAll();

    const trigger = host.querySelector<HTMLButtonElement>('[data-testid="draft-bases"]')!;
    expect(trigger.textContent).toContain("без pull");
    expect(trigger.textContent).not.toContain("pull\n");

    // Opening checkout tab shows the skipped sole repo as toggleable so the user can re-enable git pull
    trigger.click();
    await flushAll();
    const soleRow = document.querySelector<HTMLButtonElement>('[data-path="/api"]')!;
    expect(soleRow.getAttribute("aria-pressed")).toBe("false");
    soleRow.click();
    await flushAll();
    expect(firstSend.draft.baseByProject).toEqual({});
    expect(trigger.textContent).toContain("pull");
    expect(trigger.textContent).not.toContain("без pull");

    // Switch to Worktree -> edit /api base -> searching "origin/main" must NOT duplicate default row
    document.querySelector<HTMLButtonElement>('[data-testid="draft-git-mode-worktree"]')!.click();
    await flushAll();
    document.querySelector<HTMLButtonElement>('[data-path="/api"]')!.click();
    await flushAll();
    const search = document.querySelector<HTMLInputElement>('[aria-label="Поиск ветки"]')!;
    search.value = "origin/main";
    search.dispatchEvent(new Event("input", { bubbles: true }));
    await flushAll();
    const branchButtons = Array.from(document.querySelectorAll<HTMLButtonElement>(".branch-option"));
    expect(branchButtons).toHaveLength(1);
    expect(branchButtons[0].textContent).toContain("Отслеживаемая");

    // Clicking refresh inside branch picker keeps branch view open with loading state and Escape still exits editing
    document.querySelector<HTMLButtonElement>('[aria-label="Перечитать ветки с диска"]')!.click();
    await flushAll();
    expect(document.querySelector('[data-testid="draft-git-popover"]')?.textContent).toContain("Загрузка веток…");
    resolveReload!();
    await flushAll();
    expect(document.querySelector('[aria-label="Поиск ветки"]')).not.toBeNull();
  });

  it("supports keyboard open, wrap-around navigation, Home/End, and Escape focus restore in DraftLaunchBar node menu", async () => {
    const stores = createTestStores();
    const nodes: NodeInfo[] = [
      makeNode("node-a", "Alpha"),
      makeNode("node-b", "Beta"),
      makeNode("node-c", "Gamma"),
    ];
    const firstSend = stores.firstSend;
    firstSend.setNodeId("node-b");

    const comp = mount(DraftLaunchBar, {
      target: host,
      props: {
        firstSend,
        nodes,
        onRetry: vi.fn(),
        onOpenPeers: vi.fn(),
      },
    });
    mounted.push(comp);
    await flushAll();

    const trigger = host.querySelector<HTMLButtonElement>('[data-testid="draft-node"]')!;
    expect(trigger).not.toBeNull();
    trigger.focus();

    // ArrowDown on trigger opens the node selector menu and focuses the current (aria-current="true") option
    pressKey(trigger, "ArrowDown");
    await flushAll();

    const menu = document.body.querySelector<HTMLElement>('[data-testid="draft-node-menu"]')!;
    expect(menu).not.toBeNull();
    const options = Array.from(
      menu.querySelectorAll<HTMLButtonElement>('button[data-node-option="true"]'),
    );
    expect(options).toHaveLength(3);
    expect(options[1].getAttribute("aria-current")).toBe("true");
    expect(document.activeElement).toBe(options[1]);

    // ArrowDown moves to Gamma, then wraps to Alpha
    pressKey(options[1], "ArrowDown");
    expect(document.activeElement).toBe(options[2]);

    pressKey(options[2], "ArrowDown");
    expect(document.activeElement).toBe(options[0]);

    // ArrowUp wraps back to Gamma
    pressKey(options[0], "ArrowUp");
    expect(document.activeElement).toBe(options[2]);

    // Home focuses Alpha, End focuses Gamma
    pressKey(options[2], "Home");
    expect(document.activeElement).toBe(options[0]);

    pressKey(options[0], "End");
    expect(document.activeElement).toBe(options[2]);

    // Escape closes the menu and restores focus to trigger
    pressKey(options[2], "Escape");
    await flushAll();
    expect(document.body.querySelector('[data-testid="draft-node-menu"]')).toBeNull();
    expect(document.activeElement).toBe(trigger);

    // ArrowUp on trigger also opens the node selector menu
    pressKey(trigger, "ArrowUp");
    await flushAll();
    expect(document.body.querySelector('[data-testid="draft-node-menu"]')).not.toBeNull();
  });

  it("renders inline locked executor brand icon next to model search with accessible hint in open sessions", () => {
    const cap: Capabilities = {
      harness: "codex",
      models: [
        { id: "gpt-5.4", displayName: "GPT-5.4", thinkingLevels: ["low", "high"] },
      ],
      permissionModes: ["workspace-write"],
      supportsSteer: true,
      supportsThinking: true,
      supportsNativeResume: true,
      supportsSubagents: true,
      dialogAnswerMode: "protocol_acked",
    };

    const comp = mount(ComposerModelMenu, {
      target: host,
      props: {
        open: true,
        mode: "session",
        params: {
          capabilitiesList: [cap],
          activeCapability: cap,
          catalogKnown: true,
          harness: "codex",
          modelId: "gpt-5.4",
          thinkingLevel: "high",
          serviceTier: null,
          permissionMode: "workspace-write",
          permissionModeMetadataChanged: false,
        },
        onChange: vi.fn(),
      },
    });
    mounted.push(comp);
    flushSync();

    const menu = document.body.querySelector<HTMLElement>('[data-testid="composer-model-menu"]')!;
    expect(menu.querySelector('aside[aria-label="Среда"]')).toBeNull();

    const searchRow = menu.querySelector<HTMLElement>('[data-testid="composer-model-search-row"]')!;
    expect(searchRow).not.toBeNull();
    expect(searchRow.className).toContain("flex");
    expect(searchRow.className).toContain("items-center");
    expect(searchRow.className).toContain("gap-[0.4375rem]");

    const lockedBadge = searchRow.querySelector<HTMLElement>(
      '[data-testid="composer-model-locked-executor"]',
    )!;
    expect(lockedBadge).not.toBeNull();
    expect(lockedBadge.getAttribute("role")).toBe("img");
    expect(lockedBadge.getAttribute("aria-label")).toContain("Среда закреплена за сессией");
    expect(lockedBadge.querySelector('[data-executor-variant="color"]')).not.toBeNull();
    expect(searchRow.querySelector('[data-testid="composer-model-search"]')).not.toBeNull();
  });

  it("renders a working cancel control for in-flight session uploads and aborts the active PUT without auto-reuploading", async () => {
    let capturedSignal: AbortSignal | undefined;
    const putSessionUpload = vi.fn<ZavodApi["putSessionUpload"]>(
      (_nodeId, _sessionId, _attId, _file, options) =>
        new Promise((_resolve, reject) => {
          capturedSignal = options?.signal;
          options?.signal?.addEventListener("abort", () => {
            reject(new ApiError(0, "network_error", "aborted"));
          });
        }),
    );
    const stores = createTestStores({ putSessionUpload });
    const file = new File(["large payload"], "archive.tar.gz", { type: "application/gzip" });
    const uploadPromise = stores.composer.uploadFiles("node-local", "sess-1", [file]);

    const comp = mount(SessionAttachmentsList, {
      target: host,
      props: {
        get uploads() {
          return stores.composer.getDraft("node-local", "sess-1").uploads;
        },
        canWrite: true,
        isPhone: false,
        onPreview: vi.fn(),
        onReconcile: (id: string) => void stores.composer.reconcileUpload("node-local", "sess-1", id),
        onCancel: (id: string) => stores.composer.cancelUpload("node-local", "sess-1", id),
        onRetry: (id: string) => void stores.composer.retryUpload("node-local", "sess-1", id),
        onReuploadAsNew: (id: string) => void stores.composer.reuploadAsNew("node-local", "sess-1", id),
        onRemove: (id: string) => stores.composer.removeUpload("node-local", "sess-1", id),
      },
    });
    mounted.push(comp);
    await flushAll();

    const cancelBtn = host.querySelector<HTMLButtonElement>('[data-testid="session-attachment-cancel-btn"]');
    expect(cancelBtn).not.toBeNull();
    expect(cancelBtn!.disabled).toBe(false);
    expect(capturedSignal?.aborted).toBe(false);

    cancelBtn!.click();
    await uploadPromise;
    await flushAll();

    expect(capturedSignal?.aborted).toBe(true);
    expect(putSessionUpload).toHaveBeenCalledTimes(1);
    const upload = stores.composer.getDraft("node-local", "sess-1").uploads[0];
    expect(upload.status).toBe("uncertain");
    expect(host.querySelector('[data-testid="session-attachment-cancel-btn"]')).toBeNull();
  });
});
