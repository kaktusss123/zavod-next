// @vitest-environment jsdom
import { flushSync, mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Session, Stream, StreamEvent, WSClientFrame } from "../../gen/client.js";
import { ApiError, type ZavodApi } from "../../lib/api.js";
import type { KnownProjectsEntry, ProjectCatalogItem } from "../../lib/knownProjectsCatalog.svelte.js";
import { SessionStore } from "../../stores/session.svelte.js";
import ProjectPickerPopover from "../feed/ProjectPickerPopover.svelte";
import UsageTab from "../inspector/UsageTab.svelte";

function makeCatalog(): KnownProjectsEntry {
  return {
    paths: ["/Users/me/repos/zavod-next"],
    recent: [
      {
        path: "/Users/me/repos/zavod-next",
        name: "zavod-next",
        kind: "repo",
        exists: true,
      },
    ],
    discovered: [],
    roots: [
      { path: "/Users/me", label: "~" },
      { path: "/Users/me/repos", label: "~/repos" },
      { path: "/", label: "/" },
    ],
    homeDir: "/Users/me",
    supportsFsBrowse: true,
    loaded: true,
    loading: false,
    error: null,
  };
}

describe("Stage 5 UI: ProjectPickerPopover git clone & UsageTab estimated cost", () => {
  let target: HTMLDivElement;

  beforeEach(() => {
    target = document.createElement("div");
    document.body.appendChild(target);
  });

  afterEach(() => {
    target.remove();
  });

  it("clones a repository inline, handles 409 conflict recovery, and auto-selects cloned repo", async () => {
    const toggled: Array<{ path: string; nextSelected: boolean }> = [];
    const cloneMock = vi.fn<
      (
        nodeId: string,
        req: { url: string; targetDir?: string; folderName?: string },
        signal?: AbortSignal,
      ) => Promise<ProjectCatalogItem>
    >();

    // First call returns 409 conflict, second succeeds.
    cloneMock.mockRejectedValueOnce(
      new ApiError(409, "conflict", "conflict: directory /Users/me/repos/existing-app already exists"),
    );
    cloneMock.mockResolvedValueOnce({
      path: "/Users/me/repos/fresh-app",
      name: "fresh-app",
      kind: "repo",
      exists: true,
    });

    const comp = mount(ProjectPickerPopover, {
      target,
      props: {
        open: false,
        mode: "draft",
        nodeId: "local",
        nodeDisplayName: "Mac",
        selectedPaths: [],
        catalog: makeCatalog(),
        disabled: false,
        onLoadCatalog: () => {},
        onCloneProject: cloneMock,
        onTogglePath: (path, nextSelected) => {
          toggled.push({ path, nextSelected });
        },
      },
    });
    flushSync();

    // Open popover via trigger button
    const trigger = target.querySelector<HTMLButtonElement>('[data-testid="draft-projects"]');
    expect(trigger).not.toBeNull();
    trigger!.click();
    flushSync();

    // Click "Клонировать" toggle in picker header
    const cloneBtn = document.querySelector<HTMLButtonElement>('[data-testid="projects-clone-toggle"]');
    expect(cloneBtn).not.toBeNull();
    cloneBtn!.click();
    flushSync();

    const urlInput = document.querySelector<HTMLInputElement>('[data-testid="projects-clone-url-input"]');
    const form = document.querySelector<HTMLFormElement>('[data-testid="projects-clone-form"]');
    expect(urlInput).not.toBeNull();
    expect(form).not.toBeNull();

    // Enter URL -> live preview shows ~/repos/existing-app
    urlInput!.value = "https://github.com/org/existing-app.git";
    urlInput!.dispatchEvent(new Event("input", { bubbles: true }));
    flushSync();
    expect(
      document.querySelector('[data-testid="projects-clone-preview"]')?.textContent?.trim(),
    ).toBe("~/repos/existing-app");

    // Submit -> hits 409 Conflict -> shows "Выбрать существующую папку"
    form!.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
    await Promise.resolve();
    await Promise.resolve();
    flushSync();

    const useExistingBtn = document.querySelector<HTMLButtonElement>(
      '[data-testid="projects-clone-use-existing"]',
    );
    expect(useExistingBtn).not.toBeNull();
    useExistingBtn!.click();
    flushSync();
    expect(toggled).toEqual([{ path: "/Users/me/repos/existing-app", nextSelected: true }]);

    // Re-enter clone mode, clone fresh-app -> succeeds and auto-selects!
    document.querySelector<HTMLButtonElement>('[data-testid="projects-clone-toggle"]')!.click();
    flushSync();
    const urlInput2 = document.querySelector<HTMLInputElement>('[data-testid="projects-clone-url-input"]')!;
    urlInput2.value = "git@github.com:org/fresh-app.git";
    urlInput2.dispatchEvent(new Event("input", { bubbles: true }));
    flushSync();
    document
      .querySelector<HTMLFormElement>('[data-testid="projects-clone-form"]')!
      .dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
    await Promise.resolve();
    await Promise.resolve();
    flushSync();

    expect(cloneMock).toHaveBeenLastCalledWith(
      "local",
      {
        url: "git@github.com:org/fresh-app.git",
        targetDir: "~/repos",
      },
      expect.any(AbortSignal),
    );
    expect(toggled).toContainEqual({ path: "/Users/me/repos/fresh-app", nextSelected: true });

    // Cancelling an in-flight clone aborts its AbortSignal immediately.
    let capturedSignal: AbortSignal | undefined;
    cloneMock.mockImplementationOnce(
      (_nId, _req, signal) =>
        new Promise<ProjectCatalogItem>((_resolve, reject) => {
          capturedSignal = signal;
          signal?.addEventListener("abort", () => reject(new DOMException("Aborted", "AbortError")));
        }),
    );
    document.querySelector<HTMLButtonElement>('[data-testid="projects-clone-toggle"]')!.click();
    flushSync();
    const urlInput3 = document.querySelector<HTMLInputElement>('[data-testid="projects-clone-url-input"]')!;
    urlInput3.value = "https://github.com/org/slow-app.git";
    urlInput3.dispatchEvent(new Event("input", { bubbles: true }));
    flushSync();
    document
      .querySelector<HTMLFormElement>('[data-testid="projects-clone-form"]')!
      .dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
    flushSync();
    expect(capturedSignal?.aborted).toBe(false);
    document.querySelector<HTMLButtonElement>('[data-testid="projects-clone-back"]')!.click();
    flushSync();
    expect(capturedSignal?.aborted).toBe(true);

    unmount(comp);
  });

  it("renders estimated model cost with tilde and tariff note in UsageTab for root and subagent", () => {
    const transport = {
      status: "connected",
      send: vi.fn((_frame: WSClientFrame) => true),
    };
    const api = {} as unknown as ZavodApi;
    const store = new SessionStore(transport, api);
    const session: Session = {
      id: "sess-cost",
      title: "Cost demo",
      harness: "codex",
      modelId: "gpt-5.4",
      workspaceDir: "/tmp/sess-cost",
      status: "idle",
      queuePaused: false,
      hasUncertain: false,
      sandboxRestartRequired: false,
      createdAt: "2026-12-10T10:00:00.000Z",
      updatedAt: "2026-12-10T10:01:00.000Z",
    };
    const root: Stream = {
      id: "sess-cost:root",
      sessionId: "sess-cost",
      role: "root",
      title: "root",
      harness: "codex",
      modelId: "gpt-5.4",
      status: "completed",
      startedAt: "2026-12-10T10:00:00.000Z",
    };
    const sub: Stream = {
      id: "sess-cost:sub-1",
      sessionId: "sess-cost",
      role: "subagent",
      title: "Reviewer",
      harness: "agy",
      modelId: "gemini-2.5-pro",
      status: "completed",
      startedAt: "2026-12-10T10:00:10.000Z",
    };
    const events: StreamEvent[] = [
      {
        seq: 1,
        sessionId: "sess-cost",
        streamId: root.id,
        turnId: "t1",
        createdAt: "2026-12-10T10:00:30.000Z",
        payload: {
          kind: "turn",
          status: "completed",
          usage: {
            inputTokens: 200_000,
            cacheReadTokens: 100_000,
            outputTokens: 10_000,
            totalTokens: 210_000,
            usageScope: "turn",
          },
        },
      },
      {
        seq: 2,
        sessionId: "sess-cost",
        streamId: sub.id,
        turnId: "ct1",
        createdAt: "2026-12-10T10:00:40.000Z",
        payload: {
          kind: "turn",
          status: "completed",
          usage: {
            inputTokens: 100_000,
            outputTokens: 5_000,
            usageScope: "turn",
          },
        },
      },
    ];

    const subId = store.open("local", "sess-cost");
    store.handleFrame({
      type: "session.snapshot",
      subId,
      nodeId: "local",
      sessionId: "sess-cost",
      nodeEpoch: "ep-1",
      seq: 2,
      serverTime: "2026-12-10T10:01:00.000Z",
      state: {
        session,
        streams: [root, sub],
        events,
        queue: [],
        dialogs: [],
        projects: [],
        sandboxRestartRequired: false,
      },
    });

    const comp = mount(UsageTab, { target, props: { session: store } });
    flushSync();

    const rootCostEl = target.querySelector('[data-testid="usage-cost"]');
    expect(rootCostEl?.getAttribute("data-cost-estimated")).toBe("true");
    // gpt-5.4 ($2.50 in, $0.25 cache, $15 out): 100k*2.50 + 100k*0.25 + 10k*15 = $0.425 -> toFixed(2) = "$0.42"
    expect(rootCostEl?.textContent?.trim()).toBe("~$0.42");
    expect(target.querySelector('[data-testid="usage-cost-note"]')?.textContent?.trim()).toContain(
      "GPT-5.4",
    );

    const childCostEl = target.querySelector('[data-testid="usage-child-cost"]');
    expect(childCostEl?.getAttribute("data-cost-estimated")).toBe("true");
    // 100k * $1.25 + 5k * $10 = $0.175 -> toFixed(2) = "$0.17"
    expect(childCostEl?.textContent?.trim()).toBe("~$0.17");

    unmount(comp);
  });
});
