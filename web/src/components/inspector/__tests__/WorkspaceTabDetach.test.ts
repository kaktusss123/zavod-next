import { mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { NodeInfo, ProjectRef, WorkspaceView } from "../../../gen/client.js";
import { createZavodApi, type ZavodApi } from "../../../lib/api.js";
import { CommandIntake } from "../../../lib/commandIntake.svelte.js";
import { InspectorStore } from "../../../stores/inspector.svelte.js";
import { SessionStore } from "../../../stores/session.svelte.js";
import { createMockApi, flushAll, makeSession } from "../../__tests__/shellFixtures.js";
import WorkspaceTab from "../WorkspaceTab.svelte";

function makeProject(name: string, bindingId: string | undefined): ProjectRef {
  return {
    bindingId,
    name,
    canonicalPath: `/repos/${name}`,
    kind: "repo",
    addedAt: "2026-12-08T10:00:00Z",
  };
}

describe("Sol F3 — WorkspaceTab detaches exact snapshot bindingId", () => {
  let host: HTMLDivElement;

  beforeEach(() => {
    host = document.createElement("div");
    document.body.appendChild(host);
  });

  afterEach(() => {
    host.remove();
  });

  it("passes the shown card's snapshot bindingId instead of looking up a newer bindingId by name", async () => {
    const oldProj = makeProject("repo-a", "bind-old");
    const newProj = makeProject("repo-a", "bind-new");

    const staleWorkspace: WorkspaceView = {
      sessionDir: "/tmp/sess-1",
      sandboxRestartRequired: false,
      projects: [{
        project: oldProj,
        dirty: false,
        stagedCount: 0,
        unstagedCount: 0,
        untrackedCount: 0,
      }],
    };

    const detachProject = vi.fn<ZavodApi["detachProject"]>().mockResolvedValue({
      projectName: "repo-a",
      sandboxRestartRequired: false,
    });
    let resolveSecondInspect!: (v: WorkspaceView) => void;
    const inspectWorkspace = vi.fn<ZavodApi["inspectWorkspace"]>()
      .mockResolvedValueOnce(staleWorkspace)
      .mockReturnValueOnce(new Promise((resolve) => { resolveSecondInspect = resolve; }));

    const api = createMockApi({ detachProject, inspectWorkspace });
    const ws = { send: vi.fn(() => true) };
    const session = new SessionStore(ws, api);
    const subId = session.open("node-A", "sess-1");
    session.handleFrame({
      type: "session.snapshot",
      subId,
      nodeId: "node-A",
      sessionId: "sess-1",
      nodeEpoch: "epoch-1",
      seq: 1,
      state: {
        session: makeSession({ id: "sess-1", title: "Task 1" }),
        streams: [],
        events: [],
        queue: [],
        dialogs: [],
        projects: [oldProj],
        sandboxRestartRequired: false,
      },
    });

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
        expect(host.querySelector('button[aria-label="Detach project repo-a"]')).not.toBeNull();
      });

      // Another tab detaches and re-attaches repo-a in the same batch: session.projects now has bind-new,
      // while the rendered WorkspaceTab card still holds bind-old before the next inspectWorkspace settles.
      const detachBtn = host.querySelector('button[aria-label="Detach project repo-a"]') as HTMLButtonElement;
      expect(detachBtn).not.toBeNull();
      session.projects = [newProj];
      detachBtn.click();
      await flushAll();

      expect(detachProject).toHaveBeenCalledWith("node-A", "sess-1", "repo-a", "bind-old");
      // 1) initial mount, 2) workspaceScopeKey change on bindingId update, 3) post-detach refresh.
      expect(inspectWorkspace).toHaveBeenCalledTimes(3);
      resolveSecondInspect({ ...staleWorkspace, projects: [] });
    } finally {
      unmount(component);
      inspector.destroy();
    }
  });

  it("refuses detach without bindingId on new nodes and preserves legacy route on old nodes", async () => {
    const newNode: NodeInfo = {
      nodeId: "node-new",
      nodeEpoch: "epoch-1",
      supportsCommandIntake: true,
      role: "node",
      state: "online",
      name: "New",
      capabilities: [],
    };
    const oldNode: NodeInfo = {
      nodeId: "node-old",
      nodeEpoch: "epoch-1",
      supportsCommandIntake: false,
      role: "node",
      state: "online",
      name: "Old",
      capabilities: [],
    };

    const intake = new CommandIntake((id) => (id === "node-new" ? newNode : oldNode));
    const deleteSpy = vi.fn(async () => ({
      data: { projectName: "repo-a", sandboxRestartRequired: false },
      response: new Response(null, { status: 200 }),
    }));
    const client = { DELETE: deleteSpy } as unknown as Parameters<typeof createZavodApi>[0];
    const api = createZavodApi(client, "", vi.fn(), intake);

    await expect(api.detachProject("node-new", "sess-1", "repo-a", undefined)).rejects.toMatchObject({
      status: 409,
    });
    expect(deleteSpy).not.toHaveBeenCalled();

    const legacyResult = await api.detachProject("node-old", "sess-1", "repo-a", undefined);
    expect(legacyResult).toEqual({ projectName: "repo-a", sandboxRestartRequired: false });
    expect(deleteSpy).toHaveBeenCalledTimes(1);
  });
});
