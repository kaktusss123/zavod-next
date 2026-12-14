import { mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import App from "../../App.svelte";
import type { Schemas } from "../../gen/client.js";
import { ApiError, type ZavodApi } from "../../lib/api.js";
import { LayoutStore } from "../../stores/layout.svelte.js";
import type { AppStores } from "../../stores/app.svelte.js";
import { activateSession, createTestStores, flushAll } from "./shellFixtures.js";

function setInputValue(el: HTMLInputElement, value: string): void {
  el.value = value;
  el.dispatchEvent(new Event("input", { bubbles: true }));
}

async function waitPathDebounce(): Promise<void> {
  await new Promise((resolve) => setTimeout(resolve, 150));
  await flushAll();
}

describe("Project Picker Redesign: chips, discovery, inline FS browse, path autocomplete, and WorkspaceTab reuse", () => {
  let host: HTMLDivElement;
  let mounted: ReturnType<typeof mount> | null = null;
  let activeStores: AppStores | null = null;

  beforeEach(() => {
    window.history.replaceState(null, "", "/");
    host = document.createElement("div");
    document.body.appendChild(host);
  });

  afterEach(() => {
    if (mounted) {
      unmount(mounted);
      mounted = null;
    }
    activeStores?.destroy();
    activeStores = null;
    host.remove();
    document.body.innerHTML = "";
  });

  async function mountWithDiscovery(
    apiOverrides: Partial<ZavodApi> = {},
    options: { readonly supportsProjectDiscovery?: boolean; readonly viewportWidth?: number } = {},
  ): Promise<AppStores> {
    const stores = createTestStores(apiOverrides);
    stores.shell.nodes["node-local"] = {
      ...stores.shell.nodes["node-local"],
      supportsProjectDiscovery: options.supportsProjectDiscovery ?? true,
    };
    activeStores = stores;
    const layout = new LayoutStore({
      viewportWidth: options.viewportWidth ?? 1365,
      scrollbarWidth: 0,
      storage: null,
    });
    mounted = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });
    await flushAll();
    return stores;
  }

  it("renders eager dashed recent chips for 1-click multi-project assembly, hides suggestions at >=3 selected, disambiguates duplicate basenames, and excludes missing recents", async () => {
    const getProjectCatalog = vi
      .fn<NonNullable<ZavodApi["getProjectCatalog"]>>()
      .mockResolvedValue({
        homeDir: "/Users/demo",
        recent: [
          { path: "/Users/demo/repos/app", name: "app", kind: "repo", exists: true },
          { path: "/Users/demo/work/app", name: "app", kind: "repo", exists: true },
          { path: "/Users/demo/repos/gone", name: "gone", kind: "repo", exists: false },
          { path: "/Users/demo/repos/fleet", name: "fleet", kind: "repo", exists: true },
          { path: "/Users/demo/repos/docs", name: "docs", kind: "dir", exists: true },
        ],
        discovered: [
          { path: "/Users/demo/repos/agent-kit", name: "agent-kit", kind: "repo", exists: true },
        ],
        roots: [
          { path: "/Users/demo", label: "~" },
          { path: "/Users/demo/repos", label: "~/repos" },
          { path: "/", label: "/" },
        ],
      });

    const stores = await mountWithDiscovery({
      getProjectCatalog,
      listNodeDirectories: vi.fn(),
    });

    // Eagerly loaded without opening the popover
    expect(getProjectCatalog).toHaveBeenCalledWith("node-local");

    // 3 existing recent suggestion chips shown (missing 'gone' is excluded) with disambiguated basenames
    const suggestionChips = Array.from(
      host.querySelectorAll<HTMLButtonElement>('[data-testid="draft-project-recent-chip"]'),
    );
    expect(suggestionChips.map((el) => el.textContent?.trim())).toEqual([
      "repos/app",
      "work/app",
      "fleet",
    ]);
    expect(suggestionChips[0].className).not.toContain("border-dashed");

    // 1-click adds first chip -> becomes dense selected chip; 2nd click builds multi-project task
    suggestionChips[0].click();
    await flushAll();
    expect(stores.firstSend.draft.projectPaths).toEqual(["/Users/demo/repos/app"]);

    let selectedChips = Array.from(
      host.querySelectorAll<HTMLElement>('[data-testid="draft-project-selected-chip"]'),
    );
    expect(selectedChips).toHaveLength(1);
    expect(selectedChips[0].className).toContain("bg-bg-surface");

    // Add 2nd and 3rd projects via chips -> at 3 selected, suggestion chips hide
    host
      .querySelector<HTMLButtonElement>(
        '[data-testid="draft-project-recent-chip"][data-project-path="/Users/demo/work/app"]',
      )!
      .click();
    await flushAll();
    host
      .querySelector<HTMLButtonElement>(
        '[data-testid="draft-project-recent-chip"][data-project-path="/Users/demo/repos/fleet"]',
      )!
      .click();
    await flushAll();

    expect(stores.firstSend.draft.projectPaths).toEqual([
      "/Users/demo/repos/app",
      "/Users/demo/work/app",
      "/Users/demo/repos/fleet",
    ]);
    expect(
      host.querySelectorAll('[data-testid="draft-project-recent-chip"]'),
    ).toHaveLength(0);

    // 1-click remove via × restores suggestion chips
    selectedChips = Array.from(
      host.querySelectorAll<HTMLElement>('[data-testid="draft-project-selected-chip"]'),
    );
    selectedChips[0]
      .querySelector<HTMLButtonElement>('[data-testid="draft-project-chip-remove"]')!
      .click();
    await flushAll();
    expect(stores.firstSend.draft.projectPaths).toEqual([
      "/Users/demo/work/app",
      "/Users/demo/repos/fleet",
    ]);
    expect(
      host.querySelectorAll('[data-testid="draft-project-recent-chip"]').length,
    ).toBeGreaterThan(0);
  });

  it("auto-opens inline FS browse on an empty node, distinguishes plain-dir navigation vs checkbox toggle and git-repo toggle vs drill-down", async () => {
    const getProjectCatalog = vi
      .fn<NonNullable<ZavodApi["getProjectCatalog"]>>()
      .mockResolvedValue({
        homeDir: "/Users/demo",
        recent: [],
        discovered: [],
        roots: [
          { path: "/Users/demo", label: "~" },
          { path: "/", label: "/" },
        ],
      });

    const listNodeDirectories = vi
      .fn<NonNullable<ZavodApi["listNodeDirectories"]>>()
      .mockImplementation(async (_nodeId, options) => {
        const p = options?.path ?? "/Users/demo";
        if (p === "/Users/demo" || p === "~") {
          return {
            currentPath: "/Users/demo",
            parentPath: "/Users",
            homeDir: "/Users/demo",
            currentKind: "dir",
            entries: [
              { path: "/Users/demo/repos", name: "repos", kind: "dir", hidden: false },
              { path: "/Users/demo/dotfiles", name: "dotfiles", kind: "repo", hidden: false },
            ],
            truncated: false,
          };
        }
        return {
          currentPath: "/Users/demo/repos",
          parentPath: "/Users/demo",
          homeDir: "/Users/demo",
          currentKind: "dir",
          entries: [
            { path: "/Users/demo/repos/zavod-next", name: "zavod-next", kind: "repo", hidden: false },
          ],
          truncated: false,
        };
      });

    const stores = await mountWithDiscovery({ getProjectCatalog, listNodeDirectories });

    host.querySelector<HTMLButtonElement>('[data-testid="draft-projects"]')!.click();
    await flushAll();

    const menu = document.body.querySelector<HTMLElement>('[data-testid="draft-projects-menu"]')!;
    // Empty node automatically enters FS browse at $HOME
    expect(listNodeDirectories).toHaveBeenCalledWith("node-local", { path: "/Users/demo" });
    expect(menu.querySelector('[data-testid="projects-browse-breadcrumbs"]')?.textContent).toContain("~");

    // Clicking git repo body immediately toggles selection
    menu
      .querySelector<HTMLButtonElement>(
        '[data-project-path="/Users/demo/dotfiles"] [data-testid="dir-repo-toggle"]',
      )!
      .click();
    await flushAll();
    expect(stores.firstSend.draft.projectPaths).toEqual(["/Users/demo/dotfiles"]);

    // Clicking plain dir checkbox selects it without navigating
    menu
      .querySelector<HTMLButtonElement>(
        '[data-project-path="/Users/demo/repos"] [data-testid="dir-row-checkbox"]',
      )!
      .click();
    await flushAll();
    expect(stores.firstSend.draft.projectPaths).toEqual([
      "/Users/demo/dotfiles",
      "/Users/demo/repos",
    ]);

    // Uncheck repos then click its row body -> navigates inside /Users/demo/repos
    menu
      .querySelector<HTMLButtonElement>(
        '[data-project-path="/Users/demo/repos"] [data-testid="dir-row-checkbox"]',
      )!
      .click();
    await flushAll();
    menu
      .querySelector<HTMLButtonElement>(
        '[data-project-path="/Users/demo/repos"] [data-testid="dir-row-open"]',
      )!
      .click();
    await flushAll();
    expect(
      menu.querySelector('[data-testid="projects-browse-breadcrumbs"]')?.textContent,
    ).toContain("repos");

    // Select current directory button works
    menu.querySelector<HTMLButtonElement>('[data-testid="projects-select-current-dir"]')!.click();
    await flushAll();
    expect(stores.firstSend.draft.projectPaths).toContain("/Users/demo/repos");
  });

  it("supports single-input path autocomplete with Tab, POSIX validation errors, and 403/404 directory error recovery", async () => {
    const getProjectCatalog = vi
      .fn<NonNullable<ZavodApi["getProjectCatalog"]>>()
      .mockResolvedValue({
        homeDir: "/Users/demo",
        recent: [
          { path: "/Users/demo/repos/zavod-next", name: "zavod-next", kind: "repo", exists: true },
        ],
        discovered: [],
        roots: [{ path: "/Users/demo", label: "~" }],
      });

    const listNodeDirectories = vi
      .fn<NonNullable<ZavodApi["listNodeDirectories"]>>()
      .mockImplementation(async (_nodeId, options) => {
        if (options?.path === "/secret") {
          throw new ApiError(403, "forbidden", "Forbidden");
        }
        if (options?.path === "~/repos" || options?.path === "/Users/demo/repos") {
          return {
            currentPath: "/Users/demo/repos",
            parentPath: "/Users/demo",
            homeDir: "/Users/demo",
            currentKind: "dir",
            entries: [
              { path: "/Users/demo/repos/zavod-next", name: "zavod-next", kind: "repo", hidden: false },
              { path: "/Users/demo/repos/agent-kit", name: "agent-kit", kind: "repo", hidden: false },
            ],
            truncated: false,
          };
        }
        return {
          currentPath: "/Users/demo",
          parentPath: "/Users",
          homeDir: "/Users/demo",
          currentKind: "dir",
          entries: [
            { path: "/Users/demo/repos", name: "repos", kind: "dir", hidden: false },
          ],
          truncated: false,
        };
      });

    await mountWithDiscovery({ getProjectCatalog, listNodeDirectories });

    host.querySelector<HTMLButtonElement>('[data-testid="draft-projects"]')!.click();
    await flushAll();
    const menu = document.body.querySelector<HTMLElement>('[data-testid="draft-projects-menu"]')!;
    const input = menu.querySelector<HTMLInputElement>(
      'input[aria-label="Поиск проекта по имени или пути"]',
    )!;

    // Path autocomplete with Tab (debounced on uncached path)
    setInputValue(input, "~/rep");
    await waitPathDebounce();
    input.dispatchEvent(new KeyboardEvent("keydown", { key: "Tab", bubbles: true }));
    await waitPathDebounce();
    expect(input.value).toBe("~/repos/");
    expect(menu.textContent).toContain("agent-kit");

    // 403 directory error clears stale listing rows and offers parent recovery without clearing input
    setInputValue(input, "/secret/");
    await waitPathDebounce();
    expect(menu.querySelector('[data-testid="projects-dir-error"]')?.textContent).toContain(
      "Нет доступа",
    );
    expect(menu.textContent).not.toContain("agent-kit");
    expect(input.value).toBe("/secret/");

    // Invalid Windows path does not trigger fs/dirs and shows POSIX validation error on Enter
    const callsBeforeInvalid = listNodeDirectories.mock.calls.length;
    setInputValue(input, "C:\\work\\app");
    await waitPathDebounce();
    expect(listNodeDirectories).toHaveBeenCalledTimes(callsBeforeInvalid);
    input.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
    await flushAll();
    expect(menu.querySelector('[data-testid="project-path-error"]')).not.toBeNull();
    expect(input.value).toBe("C:\\work\\app");
  });

  it("reuses ProjectPickerPopover in WorkspaceTab with queued concurrent multi-project attach and inline failure isolation", async () => {
    let resolveFirst!: (res: Schemas["ProjectMutationResponse"]) => void;
    let rejectSecond!: (err: Error) => void;
    const attachProject = vi
      .fn<ZavodApi["attachProject"]>()
      .mockImplementationOnce(
        () =>
          new Promise((resolve) => {
            resolveFirst = resolve;
          }),
      )
      .mockImplementationOnce(
        () =>
          new Promise((_resolve, reject) => {
            rejectSecond = reject;
          }),
      );

    const getProjectCatalog = vi
      .fn<NonNullable<ZavodApi["getProjectCatalog"]>>()
      .mockResolvedValue({
        homeDir: "/Users/demo",
        recent: [
          { path: "/Users/demo/repos/alpha", name: "alpha", kind: "repo", exists: true },
          { path: "/Users/demo/repos/beta", name: "beta", kind: "repo", exists: true },
        ],
        discovered: [],
        roots: [{ path: "/Users/demo", label: "~" }],
      });

    const stores = await mountWithDiscovery({
      attachProject,
      getProjectCatalog,
      listNodeDirectories: vi.fn(),
    });
    activateSession(stores, [], { id: "sess-1" });
    await flushAll();

    // Empty session has "Привязать проект" toggle opening the shared ProjectPickerPopover
    const attachToggle = host.querySelector<HTMLButtonElement>(
      '[data-testid="workspace-attach-toggle"]',
    )!;
    expect(attachToggle).not.toBeNull();
    attachToggle.click();
    await flushAll();

    const menu = document.body.querySelector<HTMLElement>(
      '[data-testid="workspace-projects-menu"]',
    )!;
    expect(menu).not.toBeNull();

    // Rapidly click two projects -> both are queued sequentially instead of dropping the 2nd click
    menu
      .querySelector<HTMLButtonElement>('button[data-project-path="/Users/demo/repos/alpha"]')!
      .click();
    menu
      .querySelector<HTMLButtonElement>('button[data-project-path="/Users/demo/repos/beta"]')!
      .click();
    await flushAll();

    expect(stores.inspector.getPendingProjectPaths("node-local", "sess-1")).toEqual([
      "/Users/demo/repos/alpha",
      "/Users/demo/repos/beta",
    ]);
    expect(attachProject).toHaveBeenCalledTimes(1);
    expect(attachProject).toHaveBeenNthCalledWith(1, "node-local", "sess-1", "/Users/demo/repos/alpha");

    // Resolve first -> second starts automatically
    resolveFirst({
      project: {
        bindingId: "b-1",
        name: "alpha",
        canonicalPath: "/Users/demo/repos/alpha",
        kind: "repo",
        addedAt: "2026-12-10T00:00:00Z",
      },
      sandboxRestartRequired: false,
    });
    await flushAll();
    expect(attachProject).toHaveBeenCalledTimes(2);
    expect(attachProject).toHaveBeenNthCalledWith(2, "node-local", "sess-1", "/Users/demo/repos/beta");

    // Second fails -> error surfaces inline in popover while queue drains cleanly
    rejectSecond(new Error("Permission denied on beta"));
    await flushAll();
    expect(stores.inspector.getPendingProjectPaths("node-local", "sess-1")).toEqual([]);
    expect(menu.querySelector('[data-testid="projects-mutation-error"]')?.textContent).toContain(
      "Permission denied on beta",
    );
  });

  it("falls back to listKnownProjects without FS browse on legacy nodes lacking supportsProjectDiscovery", async () => {
    const listKnownProjects = vi
      .fn<ZavodApi["listKnownProjects"]>()
      .mockResolvedValue({ paths: ["/legacy/app"] });
    const getProjectCatalog = vi.fn<NonNullable<ZavodApi["getProjectCatalog"]>>();

    await mountWithDiscovery(
      { listKnownProjects, getProjectCatalog },
      { supportsProjectDiscovery: false },
    );

    expect(getProjectCatalog).not.toHaveBeenCalled();
    expect(listKnownProjects).toHaveBeenCalledWith("node-local");

    host.querySelector<HTMLButtonElement>('[data-testid="draft-projects"]')!.click();
    await flushAll();
    const menu = document.body.querySelector<HTMLElement>('[data-testid="draft-projects-menu"]')!;
    expect(menu.querySelector('[data-testid="projects-browse-toggle"]')).toBeNull();
    expect(menu.textContent).toContain("/legacy/app");
  });

  it("recovers catalog loading when promoteRecent runs mid-flight and preserves single popover & batch errors in WorkspaceTab", async () => {
    let resolveFirstLoad!: (res: Schemas["ProjectCatalogResponse"]) => void;
    let loadCount = 0;
    const getProjectCatalog = vi
      .fn<NonNullable<ZavodApi["getProjectCatalog"]>>()
      .mockImplementation(() => {
        loadCount += 1;
        if (loadCount === 1) {
          return new Promise((resolve) => {
            resolveFirstLoad = resolve;
          });
        }
        return Promise.resolve({
          homeDir: "/Users/demo",
          recent: [
            { path: "/Users/demo/repos/only", name: "only", kind: "repo", exists: true },
            { path: "/Users/demo/repos/fail", name: "fail", kind: "repo", exists: true },
            { path: "/Users/demo/repos/ok", name: "ok", kind: "repo", exists: true },
          ],
          discovered: [],
          roots: [{ path: "/Users/demo", label: "~" }],
        });
      });

    const detachProject = vi.fn<ZavodApi["detachProject"]>().mockResolvedValue({
      projectName: "only",
      sandboxRestartRequired: false,
    });
    const attachProject = vi
      .fn<ZavodApi["attachProject"]>()
      .mockRejectedValueOnce(new Error("First attach failed"))
      .mockResolvedValueOnce({
        project: {
          bindingId: "b-ok",
          name: "ok",
          canonicalPath: "/Users/demo/repos/ok",
          kind: "repo",
          addedAt: "2026-12-10T00:00:00Z",
        },
        sandboxRestartRequired: false,
      });

    const stores = await mountWithDiscovery({
      getProjectCatalog,
      listNodeDirectories: vi.fn(),
      detachProject,
      attachProject,
    });

    // Promote while initial load is still in flight -> must not strand loading=true
    stores.projectCatalog.promoteRecent("node-local", ["/Users/demo/repos/only"]);
    resolveFirstLoad({
      homeDir: "/Users/demo",
      recent: [],
      discovered: [],
      roots: [],
    });
    await flushAll();
    expect(stores.projectCatalog.get("node-local").loading).toBe(false);
    expect(stores.projectCatalog.get("node-local").loaded).toBe(true);

    // Activate populated session, open card-header popover, detach last project -> only ONE popover stays mounted
    activateSession(stores, [], { id: "sess-single" });
    stores.session.projects = [
      {
        bindingId: "b-only",
        name: "only",
        canonicalPath: "/Users/demo/repos/only",
        kind: "repo",
        addedAt: "2026-12-10T00:00:00Z",
      },
    ];
    await flushAll();

    host
      .querySelector<HTMLButtonElement>('[data-testid="workspace-attach-toggle"]')!
      .click();
    await flushAll();
    expect(
      document.body.querySelectorAll('[data-testid="workspace-projects-menu"]'),
    ).toHaveLength(1);

    // Detach the only project while popover is open
    const menu = document.body.querySelector<HTMLElement>(
      '[data-testid="workspace-projects-menu"]',
    )!;
    menu
      .querySelector<HTMLButtonElement>('button[data-project-path="/Users/demo/repos/only"]')!
      .click();
    stores.session.projects = [];
    await flushAll();
    expect(
      document.body.querySelectorAll('[data-testid="workspace-projects-menu"]'),
    ).toHaveLength(1);

    // Queue [failing, succeeding] attach batch -> failure message persists after 2nd succeeds
    menu
      .querySelector<HTMLButtonElement>('button[data-project-path="/Users/demo/repos/fail"]')!
      .click();
    menu
      .querySelector<HTMLButtonElement>('button[data-project-path="/Users/demo/repos/ok"]')!
      .click();
    await flushAll();
    expect(menu.querySelector('[data-testid="projects-mutation-error"]')?.textContent).toContain(
      "First attach failed",
    );
  });
});
