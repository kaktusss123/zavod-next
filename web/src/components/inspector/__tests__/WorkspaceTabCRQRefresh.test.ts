import { mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { ProjectRef, Schemas, WorkspaceView } from "../../../gen/client.js";
import type { ZavodApi } from "../../../lib/api.js";
import { InspectorStore } from "../../../stores/inspector.svelte.js";
import { SessionStore } from "../../../stores/session.svelte.js";
import { createMockApi, flushAll, makeSession } from "../../__tests__/shellFixtures.js";
import WorkspaceTab from "../WorkspaceTab.svelte";

function makeRepo(name: string): ProjectRef {
  return {
    bindingId: `bind-${name}`,
    name,
    canonicalPath: `/repos/${name}`,
    kind: "repo",
    addedAt: "2026-12-17T10:00:00Z",
  };
}

function makeCRQ(overrides: Partial<Schemas["ChangeRequest"]> = {}): Schemas["ChangeRequest"] {
  return {
    provider: "gitlab",
    host: "gitlab.example.com",
    repoPath: "org/demo-kit",
    number: 93,
    projectName: "demo-kit",
    branch: "feat/ci",
    title: "Old MR title",
    url: "https://gitlab.example.com/org/demo-kit/-/merge_requests/93",
    state: "open",
    ciState: "passed",
    ciUrl: "https://gitlab.example.com/org/demo-kit/-/pipelines/700",
    ciRunId: "700",
    source: "branch",
    updatedAt: "2026-12-17T10:00:00Z",
    ...overrides,
  };
}

function openSession(session: SessionStore, sessionId: string, project: ProjectRef): void {
  const subId = session.open("node-A", sessionId);
  session.handleFrame({
    type: "session.snapshot",
    subId,
    nodeId: "node-A",
    sessionId,
    nodeEpoch: "epoch-1",
    seq: 1,
    state: {
      session: makeSession({ id: sessionId, title: `Task ${sessionId}` }),
      streams: [],
      events: [],
      queue: [],
      dialogs: [],
      projects: [project],
      sandboxRestartRequired: false,
    },
  });
}

describe("WorkspaceTab manual change-request refresh error handling", () => {
  let host: HTMLDivElement;

  beforeEach(() => {
    host = document.createElement("div");
    document.body.appendChild(host);
  });

  afterEach(() => {
    host.remove();
  });

  it("shows an error on failed manual refresh, still reloads partial updates, and clears on retry or session switch", async () => {
    const repo = makeRepo("demo-kit");
    const initialCRQ = makeCRQ({ source: "manual", branch: undefined, state: "unknown", ciState: "unknown" });
    const partialCRQ = makeCRQ({ source: "manual", title: "New MR title" });
    const recoveredCRQ = makeCRQ({ source: "manual", title: "New MR title", updatedAt: "2026-12-17T11:05:00Z" });

    const makeView = (crq: Schemas["ChangeRequest"]): WorkspaceView => ({
      sessionDir: "/tmp/sess-1",
      sandboxRestartRequired: false,
      projects: [
        {
          project: repo,
          branch: "feat/ci",
          dirty: false,
          stagedCount: 0,
          unstagedCount: 0,
          untrackedCount: 0,
        },
      ],
      changeRequests: [crq],
    });

    const inspectWorkspace = vi
      .fn<ZavodApi["inspectWorkspace"]>()
      .mockResolvedValueOnce(makeView(initialCRQ))
      .mockResolvedValueOnce(makeView(partialCRQ))
      .mockResolvedValueOnce(makeView(recoveredCRQ))
      .mockResolvedValueOnce(makeView(recoveredCRQ));

    const refreshSessionChangeRequests = vi
      .fn<NonNullable<ZavodApi["refreshSessionChangeRequests"]>>()
      .mockRejectedValueOnce(new Error("glab api mr view: 500 Internal Server Error"))
      .mockResolvedValueOnce({ changeRequests: [recoveredCRQ] })
      .mockRejectedValueOnce(new Error("network offline"));

    const api = createMockApi({ inspectWorkspace, refreshSessionChangeRequests });
    const ws = { send: vi.fn(() => true) };
    const session = new SessionStore(ws, api);
    openSession(session, "sess-1", repo);

    const inspector = new InspectorStore(session, api);
    const component = mount(WorkspaceTab, {
      target: host,
      props: {
        session,
        inspector,
        writeDisabledReason: null,
        active: true,
      },
    });

    try {
      await vi.waitFor(() => {
        expect(host.querySelector('[data-testid="workspace-crq-refresh-btn"]')).not.toBeNull();
      });

      expect(host.querySelector('[data-testid="workspace-unmatched-crqs"]')?.textContent).toContain("!93");

      const refreshBtn = host.querySelector(
        '[data-testid="workspace-crq-refresh-btn"]',
      ) as HTMLButtonElement;

      // 1. Failed manual refresh surfaces the error and reloads workspace so partial updates show.
      refreshBtn.click();
      await vi.waitFor(() => {
        expect(host.textContent).toContain(
          "Не удалось обновить статус PR/MR и CI: glab api mr view: 500 Internal Server Error",
        );
      });
      expect(inspectWorkspace).toHaveBeenCalledTimes(2);
      const mrLink = host.querySelector(
        '[data-testid="workspace-project-crqs-demo-kit"] [data-testid="crq-badge-gitlab-93"] a',
      ) as HTMLAnchorElement | null;
      expect(mrLink?.getAttribute("aria-label")).toContain("New MR title");
      expect(refreshBtn.disabled).toBe(false);

      // 2. Subsequent successful manual refresh clears the error banner.
      refreshBtn.click();
      await vi.waitFor(() => {
        expect(host.textContent).not.toContain("Не удалось обновить статус PR/MR и CI");
      });
      expect(inspectWorkspace).toHaveBeenCalledTimes(3);

      // 3. Another failure is cleared when switching to a different session.
      refreshBtn.click();
      await vi.waitFor(() => {
        expect(host.textContent).toContain(
          "Не удалось обновить статус PR/MR и CI: network offline",
        );
      });
      openSession(session, "sess-2", repo);
      await flushAll();
      await vi.waitFor(() => {
        expect(host.textContent).not.toContain("Не удалось обновить статус PR/MR и CI");
      });
    } finally {
      unmount(component);
      inspector.destroy();
    }
  });
});
