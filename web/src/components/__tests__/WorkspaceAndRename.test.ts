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
  makeSession,
} from "./shellFixtures.js";

function deferred<T>() {
  let resolve!: (value: T) => void;
  const promise = new Promise<T>((r) => {
    resolve = r;
  });
  return { promise, resolve };
}

describe("Rename WS authority and WorkspaceTab writeDisabledReason", () => {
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

  it("explains project access only in a restricted conversation without disabling manual attachment", async () => {
    const stores = createTestStores();
    activateSession(stores);
    const layout = new LayoutStore({ viewportWidth: 1365, storage: null });
    layout.openRight();
    const component = mount(App, { target: host, props: { stores, layout, autoStart: false } });
    const panel = () => host.querySelector('#zavod-details [data-testid="workspace-scroll-list"]')!;
    try {
      await flushAll();
      expect(panel().textContent).not.toContain("Pi не читает файлы");
      stores.shell.sessionsByNode["node-local"][0].analysisOnly = true;
      await flushAll();
      expect(panel().textContent).toContain("Pi не читает файлы");
      expect(panel().querySelector<HTMLButtonElement>('[data-testid="workspace-attach-toggle"]')!.disabled).toBe(false);
    } finally {
      await unmount(component);
    }
  });

  it("keeps the newer WS session title when an earlier delayed rename PATCH resolves last", async () => {
    const p1 = deferred<Session>();
    const p2 = deferred<Session>();
    const stores = createTestStores({
      patchSession: vi
        .fn<ZavodApi["patchSession"]>()
        .mockReturnValueOnce(p1.promise)
        .mockReturnValueOnce(p2.promise),
    });

    const subId = stores.session.open("node-local", "sess-1");
    stores.session.handleFrame({
      type: "session.snapshot",
      subId,
      nodeId: "node-local",
      sessionId: "sess-1",
      nodeEpoch: "epoch-1",
      seq: 1,
      state: {
        session: makeSession({ title: "Initial title" }),
        streams: [],
        events: [],
        queue: [],
        dialogs: [],
        projects: [],
        sandboxRestartRequired: false,
      },
    });

    const layout = new LayoutStore({ viewportWidth: 1365, storage: null });
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    async function renameTo(nextTitle: string): Promise<HTMLInputElement> {
      const existingMenu = document.body.querySelector<HTMLElement>('[data-testid="session-title-menu"]');
      if (!existingMenu) {
        host.querySelector<HTMLButtonElement>('[data-testid="session-title-menu-trigger"]')!.click();
        await flushAll();
      }
      const menu = document.body.querySelector<HTMLElement>('[data-testid="session-title-menu"]')!;
      Array.from(menu.querySelectorAll("button"))
        .find((b) => b.textContent?.includes("Переименовать…"))!
        .click();
      await flushAll();
      const input = document.body.querySelector<HTMLInputElement>('input[aria-label="Название сессии"]')!;
      input.value = nextTitle;
      input.dispatchEvent(new Event("input", { bubbles: true }));
      input.form!.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
      await flushAll();
      return input;
    }

    try {
      await flushAll();
      const firstInput = await renameTo("First delayed title");
      firstInput.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
      await flushAll();
      await renameTo("Second fresh title");

      const firstSess = makeSession({ title: "First delayed title" });
      const secondSess = makeSession({ title: "Second fresh title" });
      stores.session.handleFrame({
        type: "session.events",
        subId,
        nodeId: "node-local",
        sessionId: "sess-1",
        nodeEpoch: "epoch-1",
        events: [
          {
            seq: 2,
            sessionId: "sess-1",
            streamId: "stream-root",
            createdAt: "2026-12-06T00:01:00Z",
            payload: { kind: "session", action: "updated", session: firstSess },
          },
          {
            seq: 3,
            sessionId: "sess-1",
            streamId: "stream-root",
            createdAt: "2026-12-06T00:02:00Z",
            payload: { kind: "session", action: "updated", session: secondSess },
          },
        ],
      });
      p2.resolve(secondSess);
      await flushAll();

      // Delayed first HTTP response arrives last and must not overwrite the newer title.
      p1.resolve(firstSess);
      await flushAll();

      expect(stores.session.session?.title).toBe("Second fresh title");
      expect(host.querySelector('[data-testid="session-title"]')?.textContent?.trim()).toBe(
        "Second fresh title",
      );
    } finally {
      unmount(component);
    }
  });

  it.each([
    ["inspected workspace projects", true],
    ["fallback session projects", false],
  ] as const)(
    "propagates exact writeDisabledReason to WorkspaceTab Attach and Detach (%s)",
    async (_label, hasWorkspaceView) => {
      const projectRef = {
        name: "zavod-next",
        canonicalPath: "/Users/dev/zavod-next",
        kind: "worktree" as const,
        addedAt: "2026-12-06T00:00:00Z",
      };
      const inspectWorkspace: ZavodApi["inspectWorkspace"] = hasWorkspaceView
        ? vi.fn<ZavodApi["inspectWorkspace"]>().mockResolvedValue({
            sessionDir: "/tmp/session",
            projects: [
              {
                project: projectRef,
                branch: "main",
                headSha: "1234567890abcdef",
                dirty: false,
                stagedCount: 0,
                unstagedCount: 0,
                untrackedCount: 0,
              },
            ],
            sandboxRestartRequired: false,
          })
        : vi
            .fn<ZavodApi["inspectWorkspace"]>()
            .mockRejectedValue(new Error("Workspace inspect unavailable"));

      const stores = createTestStores({
        inspectWorkspace,
        listKnownProjects: vi.fn<ZavodApi["listKnownProjects"]>().mockResolvedValue({
          paths: ["/Users/dev/zavod-next", "/Users/dev/another-repo"],
        }),
      });
      activateSession(stores, [], { status: "idle" });
      stores.session.projects = [projectRef];
      const layout = new LayoutStore({ viewportWidth: 1365, storage: null });
      layout.openRight();

      const component = mount(App, {
        target: host,
        props: { stores, layout, autoStart: false },
      });

      const attachToggle = () =>
        host.querySelector<HTMLButtonElement>(
          '#zavod-details [data-testid="workspace-attach-toggle"]',
        )!;
      const detachBtn = () =>
        host.querySelector<HTMLButtonElement>(
          '#zavod-details button[aria-label="Отвязать проект zavod-next"]',
        )!;
      const descOf = (btn: HTMLButtonElement) =>
        document.getElementById(btn.getAttribute("aria-describedby") ?? "")?.textContent ?? "";

      const setNodeState = (state?: "online" | "offline") => {
        stores.shell.nodes = state
          ? {
              "node-local": {
                nodeId: "node-local",
                name: "work-mac",
                role: "local",
                state,
                nodeEpoch: "epoch-1",
                capabilities: [],
              },
            }
          : {};
      };

      const blockedCases: Array<[() => void, string]> = [
        [() => { stores.session.resyncing = true; }, "Unavailable while resyncing session"],
        [
          () => {
            stores.session.resyncing = false;
            stores.ws.status = "reconnecting";
          },
          "Unavailable while reconnecting to the server",
        ],
        [
          () => {
            stores.ws.status = "connected";
            stores.session.subscriptionError = "internal_error";
          },
          "Unavailable while session is read-only",
        ],
        [
          () => {
            stores.session.subscriptionError = null;
            setNodeState(undefined);
          },
          "Waiting for node status",
        ],
        [() => setNodeState("offline"), "Unavailable while node is offline"],
      ];

      try {
        await flushAll();
        attachToggle().click();
        await flushAll();
        expect(
          document.body.querySelector('[data-testid="workspace-projects-menu"]'),
        ).not.toBeNull();

        for (const [applyState, expectedReason] of blockedCases) {
          applyState();
          await flushAll();
          expect(
            document.body.querySelector('[data-testid="workspace-projects-menu"]'),
          ).toBeNull();
          expect(attachToggle().disabled).toBe(true);
          expect(detachBtn().disabled).toBe(true);
          expect(descOf(attachToggle())).toContain(expectedReason);
          expect(descOf(detachBtn())).toContain(expectedReason);
          if (!expectedReason.includes("offline")) {
            expect(descOf(attachToggle())).not.toContain("offline");
            expect(descOf(detachBtn())).not.toContain("offline");
          }
        }

        // Restored online write access
        setNodeState("online");
        await flushAll();
        expect(detachBtn().disabled).toBe(false);
        expect(descOf(detachBtn())).toBe("Отвязать проект");
        expect(attachToggle().disabled).toBe(false);
        expect(descOf(attachToggle())).toBe("Привязать проект");

        attachToggle().click();
        await flushAll();
        const menu = document.body.querySelector<HTMLElement>(
          '[data-testid="workspace-projects-menu"]',
        )!;
        expect(menu).not.toBeNull();
        const pathInput = menu.querySelector<HTMLInputElement>(
          'input[aria-label="Поиск проекта по имени или пути"]',
        )!;
        pathInput.value = "/Users/dev/another-repo";
        pathInput.dispatchEvent(new Event("input", { bubbles: true }));
        await flushAll();
        expect(menu.querySelector('[data-testid="project-path-error"]')).toBeNull();
      } finally {
        unmount(component);
      }
    },
  );
});
