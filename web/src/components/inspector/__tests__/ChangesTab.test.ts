import { mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { WorkspaceDiff } from "../../../gen/client.js";
import type { ZavodApi } from "../../../lib/api.js";
import {
  activateSession,
  createTestStores,
  flushAll,
} from "../../__tests__/shellFixtures.js";
import ChangesTab from "../ChangesTab.svelte";

function deferred<T>() {
  let resolve!: (value: T) => void;
  const promise = new Promise<T>((r) => {
    resolve = r;
  });
  return { promise, resolve };
}

function makeDiff(path: string, patch: string): WorkspaceDiff {
  return {
    files: [
      {
        projectName: "zavod-next",
        path,
        status: "modified",
        staged: false,
        additions: 1,
        deletions: 0,
        binary: false,
        truncated: false,
        patch,
      },
    ],
    truncated: false,
  };
}

describe("ChangesTab unmount request invalidation", () => {
  let host: HTMLDivElement;

  beforeEach(() => {
    host = document.createElement("div");
    document.body.appendChild(host);
  });

  afterEach(() => {
    host.remove();
    vi.restoreAllMocks();
  });

  it("ignores a delayed diff response from an unmounted instance after remount receives a fresh diff", async () => {
    const delayedStale = deferred<WorkspaceDiff>();
    const freshAfterRemount = deferred<WorkspaceDiff>();
    const getLocalDiff = vi
      .fn<ZavodApi["getLocalDiff"]>()
      .mockReturnValueOnce(delayedStale.promise)
      .mockReturnValueOnce(freshAfterRemount.promise);

    const stores = createTestStores({ getLocalDiff });
    activateSession(stores);

    const staleDiff = makeDiff("src/stale.ts", "@@ -1 +1 @@\n+stale");
    const freshDiff = makeDiff("src/fresh.ts", "@@ -1 +1 @@\n+fresh");
    const scopeKey = JSON.stringify(["node-local", "sess-1", "", "[]"]);

    let activeMount = mount(ChangesTab, {
      target: host,
      props: {
        session: stores.session,
        inspector: stores.inspector,
        active: true,
      },
    });

    try {
      await flushAll();
      expect(getLocalDiff).toHaveBeenCalledTimes(1);

      // Simulate responsive panel mode switch unmounting the old ChangesTab
      // while its diff request is still in flight, then mounting a new one
      // for the same address, generation, scope, and workspaceRevision.
      unmount(activeMount);
      activeMount = mount(ChangesTab, {
        target: host,
        props: {
          session: stores.session,
          inspector: stores.inspector,
          active: true,
        },
      });
      await flushAll();
      expect(getLocalDiff).toHaveBeenCalledTimes(2);

      // The remounted instance resolves first with fresh diff data.
      freshAfterRemount.resolve(freshDiff);
      await flushAll();

      expect(
        stores.inspector.getActiveDiff(
          "node-local",
          "sess-1",
          stores.session.openGeneration,
          scopeKey,
          stores.session.workspaceRevision,
        ),
      ).toEqual(freshDiff);
      expect(host.textContent).toContain("src/fresh.ts");

      // The delayed response from the destroyed instance arrives last and must
      // not overwrite the fresh diff in the shared InspectorStore.
      delayedStale.resolve(staleDiff);
      await flushAll();

      expect(
        stores.inspector.getActiveDiff(
          "node-local",
          "sess-1",
          stores.session.openGeneration,
          scopeKey,
          stores.session.workspaceRevision,
        ),
      ).toEqual(freshDiff);
      expect(host.textContent).toContain("src/fresh.ts");
      expect(host.textContent).not.toContain("src/stale.ts");
    } finally {
      unmount(activeMount);
    }
  });
});
