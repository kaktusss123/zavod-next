import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  createMockApi,
  makeSession,
} from "../../components/__tests__/shellFixtures.js";
import type { FileContent, Schemas, WorkspaceDiff } from "../../gen/client.js";
import type { ZavodApi } from "../../lib/api.js";
import { createAppStores, type AppStores } from "../../stores/app.svelte.js";
import type { ReadingSnapshot } from "../../stores/readingState.svelte.js";
import { computeTextFingerprint } from "../feedReadingAnchor.js";
import { SessionNavigationController } from "../sessionNavigation.js";
import { formatSessionHash } from "../sessionRoute.js";

function makeReadingSnapshot(nodeEpoch = "epoch-1"): ReadingSnapshot {
  return {
    followBottom: false,
    anchor: {
      turnId: "turn-2",
      segmentId: "msg-2",
      blockIndex: 0,
      blockTag: "P",
      blockFingerprint: computeTextFingerprint("Anchored text"),
      offsetPx: 40,
      withinBlockRatio: 0,
    },
    selection: null,
    focus: null,
    nodeEpoch,
    capturedAt: 1000,
  };
}

function seedSessionMetadata(
  app: AppStores,
  nodeId: string,
  sessionId: string,
  tag: string,
  scopeKey?: string,
) {
  const addr = { nodeId, sessionId, streamId: "root" };
  app.readingState.saveSnapshot(addr, makeReadingSnapshot(`epoch-${tag}`));
  app.readingState.toggleGroup(addr, "grp-1");
  app.inspector.setAttachPath(nodeId, sessionId, `/repo/${tag}`);
  app.inspector.changes.setProjectFilter(nodeId, sessionId, `repo-${tag}`);
  app.inspector.changes.toggleExpandedPath(nodeId, sessionId, `${tag}.ts`);
  if (scopeKey) {
    app.inspector.changes.setScrollTop(nodeId, sessionId, scopeKey, 180);
  }
  return addr;
}

function expectMetadataCleared(
  app: AppStores,
  nodeId: string,
  sessionId: string,
): void {
  const addr = { nodeId, sessionId, streamId: "root" };
  expect(app.readingState.getSnapshot(addr)).toBeUndefined();
  expect(app.readingState.isGroupExpanded(addr, "grp-1")).toBe(false);
  expect(app.inspector.getWorkspaceState(nodeId, sessionId)).toEqual({
    attachPath: "",
    mutating: false,
    mutationError: null,
  });
  expect(app.inspector.changes.getSessionState(nodeId, sessionId)).toEqual({
    projectFilter: "",
    expandedPaths: {},
    scrollTop: 0,
    scrollScopeKey: null,
  });
}

describe("Authoritative not_found cleanup via SessionStore and hash sync via SessionNavigationController", () => {
  beforeEach(() => {
    window.history.replaceState(null, "", "/");
  });

  afterEach(() => {
    window.history.replaceState(null, "", "/");
    vi.restoreAllMocks();
  });

  it("clears ReadingStateStore and InspectorStore once on verified not_found, drops late responses and captures, preserves sibling nodes, and clears URL hash", async () => {
    let rejectAttach!: (err: Error) => void;
    let resolveDiff!: (diff: WorkspaceDiff) => void;
    let resolveFile!: (file: FileContent) => void;

    const api = createMockApi({
      attachProject: vi.fn<ZavodApi["attachProject"]>().mockImplementationOnce(
        () => new Promise((_resolve, reject) => (rejectAttach = reject)),
      ),
      getLocalDiff: vi.fn<ZavodApi["getLocalDiff"]>().mockImplementationOnce(
        () => new Promise((resolve) => (resolveDiff = resolve)),
      ),
      readSessionFile: vi.fn<ZavodApi["readSessionFile"]>().mockImplementationOnce(
        () => new Promise((resolve) => (resolveFile = resolve)),
      ),
    });
    const app = createAppStores({ api });
    const { session, readingState, inspector } = app;
    const clearReadingSpy = vi.spyOn(readingState, "clearSessions");
    const clearInspectorSpy = vi.spyOn(inspector, "clearSessions");
    const nav = new SessionNavigationController(session, readingState);
    const unmountNav = nav.mount();

    try {
      // Deliberately omit shell.snapshot so ShellStore has no record of shared-id.
      const subId = session.open("node-a", "shared-id");
      session.handleFrame({
        type: "session.snapshot",
        subId,
        nodeId: "node-a",
        sessionId: "shared-id",
        nodeEpoch: "epoch-a",
        seq: 1,
        state: {
          session: makeSession({ id: "shared-id" }),
          streams: [],
          events: [],
          queue: [],
          dialogs: [],
          projects: [],
          sandboxRestartRequired: false,
        },
      });
      nav.syncEffect(session.activeNodeId, session.activeSessionId, false);
      expect(window.location.hash).toBe(formatSessionHash("node-a", "shared-id"));

      const scopeKey = JSON.stringify(["node-a", "shared-id", "", "[]"]);
      const scopeA = {
        nodeId: "node-a",
        sessionId: "shared-id",
        openGeneration: session.openGeneration,
        scopeKey,
        project: "",
        revision: session.workspaceRevision,
      };
      const addrA = seedSessionMetadata(app, "node-a", "shared-id", "a", scopeKey);
      const addrB = seedSessionMetadata(app, "node-b", "shared-id", "b");

      const captureSpy = vi.fn(() => {
        readingState.saveSnapshot(addrA, makeReadingSnapshot("epoch-a"));
      });
      const unregisterCapture = readingState.registerCapture(captureSpy, addrA);

      const pendingAttach = inspector.attachProject("node-a", "shared-id");
      const pendingDiff = inspector.changes.refresh(scopeA);
      const pendingFile = inspector.openFile("node-a", "shared-id", "a.ts", "/repo/a/a.ts");

      // Negative controls: stale subId, non-not_found error, offline status, WS disconnect.
      session.handleFrame({
        type: "session.subscription_error",
        subId: "stale-sub-id",
        nodeId: "node-a",
        sessionId: "shared-id",
        code: "not_found",
      });
      session.handleFrame({
        type: "session.subscription_error",
        subId,
        nodeId: "node-a",
        sessionId: "shared-id",
        code: "node_offline",
      });
      session.handleFrame({
        type: "node.status",
        nodeId: "node-a",
        state: "offline",
        nodeEpoch: "epoch-a",
      });
      app.ws.disconnect();

      expect(clearReadingSpy).not.toHaveBeenCalled();
      expect(clearInspectorSpy).not.toHaveBeenCalled();
      expect(readingState.getSnapshot(addrA)).toBeDefined();
      expect(inspector.viewer.open).toBe(true);

      // Authoritative not_found clears both stores exactly once; navigation only clears hash.
      session.handleFrame({
        type: "session.subscription_error",
        subId,
        nodeId: "node-a",
        sessionId: "shared-id",
        code: "not_found",
      });
      nav.syncEffect(
        session.activeNodeId,
        session.activeSessionId,
        session.subscriptionError === "not_found",
      );

      expect(clearReadingSpy).toHaveBeenCalledTimes(1);
      expect(clearInspectorSpy).toHaveBeenCalledTimes(1);
      expect(window.location.hash).toBe("");
      expectMetadataCleared(app, "node-a", "shared-id");
      expect(inspector.viewer.open).toBe(false);
      expect(inspector.changes.getView(scopeA).data).toBeNull();

      // Leaving the not_found view must not re-save deleted reading state via late capture.
      nav.navigateToEmpty();
      expect(captureSpy).not.toHaveBeenCalled();
      expect(readingState.getSnapshot(addrA)).toBeUndefined();

      // Sibling node-b/shared-id stays untouched.
      expect(readingState.getSnapshot(addrB)).toBeDefined();
      expect(readingState.isGroupExpanded(addrB, "grp-1")).toBe(true);
      expect(inspector.getWorkspaceState("node-b", "shared-id").attachPath).toBe("/repo/b");
      expect(inspector.changes.getSessionState("node-b", "shared-id").projectFilter).toBe("repo-b");

      // Late HTTP results must not resurrect cleared metadata, diff, or viewer.
      rejectAttach(new Error("Session deleted"));
      expect(await pendingAttach).toBe(false);
      resolveDiff({ files: [] as Schemas["DiffFile"][], truncated: false });
      await pendingDiff;
      resolveFile({
        path: "/repo/a/a.ts",
        content: "stale",
        sizeBytes: 5,
        truncated: false,
        binary: false,
      });
      await pendingFile;

      expectMetadataCleared(app, "node-a", "shared-id");
      expect(inspector.changes.getView(scopeA).data).toBeNull();
      expect(inspector.viewer.open).toBe(false);
      expect(inspector.viewer.file).toBeNull();

      unregisterCapture();
    } finally {
      unmountNav();
      app.destroy();
    }
  });

  it("leaves auth-redeem fragments untouched on popstate, hashchange, and reactive syncEffect", () => {
    const app = createAppStores({ api: createMockApi() });
    const { session, readingState } = app;
    const captureSpy = vi.spyOn(readingState, "captureActive");
    const closeSpy = vi.spyOn(session, "close");
    const nav = new SessionNavigationController(session, readingState);
    const unmountNav = nav.mount();

    try {
      session.open("node-a", "sess-1");
      nav.syncEffect(session.activeNodeId, session.activeSessionId, false);
      expect(window.location.hash).toBe(formatSessionHash("node-a", "sess-1"));

      for (const authHash of [
        "#/auth/redeem?id=sess-2&code=secret-2",
        "#/auth/redeem?token=legacy-token",
      ]) {
        window.history.replaceState(null, "", authHash);
        window.dispatchEvent(new PopStateEvent("popstate"));
        window.dispatchEvent(new HashChangeEvent("hashchange"));
        nav.syncEffect(session.activeNodeId, session.activeSessionId, false);

        expect(window.location.hash).toBe(authHash);
        expect(captureSpy).not.toHaveBeenCalled();
        expect(closeSpy).not.toHaveBeenCalled();
      }
    } finally {
      unmountNav();
      app.destroy();
    }
  });

  it("stores only opaque keys in history.state without leaking queries/paths to URL, supports Back/Forward, returnToSearch, returnToMessage, and purges revoked file roots", () => {
    const app = createAppStores({ api: createMockApi() });
    const { session, readingState } = app;
    const restoredSteps: Array<{ kind: string; query?: string; filePath?: string; revokedReason?: string }> = [];
    const nav = new SessionNavigationController(session, readingState, {
      onRestoreStep: (step) => {
        restoredSteps.push({
          kind: step.kind,
          query: step.palette?.query,
          filePath: step.file?.filePath,
          revokedReason: step.revokedReason,
        });
      },
    });
    const unmountNav = nav.mount();

    try {
      nav.selectSession("node-a", "sess-1");
      const fileRoot = {
        nodeId: "node-a",
        nodeEpoch: "epoch-1",
        sessionId: "sess-1",
        rootKind: "project" as const,
        projectName: "repo-a",
        bindingId: "b-1",
        canonicalPath: "/work/repo-a",
        addedAt: "2026-01-01T00:00:00Z",
      };

      const fileStep = nav.pushViewStep({
        kind: "file",
        file: {
          root: fileRoot,
          fileKey: "k1",
          requestedPath: "/work/repo-a/secret/credentials.ts",
          filePath: "secret/credentials.ts",
          targetLine: { line: 146 },
          scrollTop: 0,
          inFileQuery: "TOP_SECRET_QUERY",
          inFileMatchIndex: 1,
        },
      });

      // Verify URL and history.state NEVER leak file paths, queries, or selections.
      expect(window.location.href).not.toContain("credentials");
      expect(window.location.href).not.toContain("TOP_SECRET_QUERY");
      expect(window.history.state).toEqual({ zavodNavKey: fileStep.key });

      const paletteStep = nav.pushViewStep({
        kind: "palette",
        palette: {
          query: "sensitive-search-text",
          nodeFilter: "all",
          selectedIndex: 2,
          scrollTop: 80,
        },
      });
      expect(window.location.href).not.toContain("sensitive-search-text");
      expect(window.history.state).toEqual({ zavodNavKey: paletteStep.key });

      nav.pushViewStep({
        kind: "settings",
        settings: { sectionId: "delivery", fieldId: "busySubmitMode" },
      });

      const summary = nav.getReturnSummary();
      expect(summary.canReturnToSearch).toBe(true);
      expect(summary.canReturnToMessage).toBe(true);

      // Return to search restores palette query in memory.
      expect(nav.returnToSearch()).toBe(true);
      expect(restoredSteps.at(-1)).toMatchObject({
        kind: "palette",
        query: "sensitive-search-text",
      });

      // Return to message restores originating session step.
      expect(nav.returnToMessage()).toBe(true);
      expect(restoredSteps.at(-1)).toMatchObject({ kind: "session" });

      // Detach project root -> simulate popstate back to fileStep -> revokedReason prevents restoring file.
      nav.invalidateRoot(fileRoot);
      window.history.replaceState({ zavodNavKey: fileStep.key }, "", formatSessionHash("node-a", "sess-1"));
      window.dispatchEvent(new PopStateEvent("popstate"));
      // Coalesce duplicate hashchange for same signature.
      window.dispatchEvent(new HashChangeEvent("hashchange"));

      expect(restoredSteps.at(-1)?.filePath).toBeUndefined();
      expect(restoredSteps.at(-1)?.revokedReason).toContain("repo-a");
    } finally {
      unmountNav();
      app.destroy();
    }
  });

  it("generates unique uuidv7 keys across reloads and rejects mismatched history route collisions", () => {
    const app1 = createAppStores({ api: createMockApi() });
    const nav1 = new SessionNavigationController(app1.session, app1.readingState);
    const unmount1 = nav1.mount();
    let keyFromFirstLoad: string;
    try {
      nav1.selectSession("node-a", "sess-1");
      keyFromFirstLoad = nav1.currentStep!.key;
      expect(keyFromFirstLoad).toMatch(/^nav-[0-9a-f-]{36}$/);
    } finally {
      unmount1();
      app1.destroy();
    }

    // Simulate a page reload creating a brand-new controller instance.
    window.history.replaceState(null, "", "");
    const app2 = createAppStores({ api: createMockApi() });
    const restored: Array<{ kind: string; sessionId: string | null }> = [];
    const nav2 = new SessionNavigationController(app2.session, app2.readingState, {
      onRestoreStep: (step) => {
        restored.push({ kind: step.kind, sessionId: step.sessionId });
      },
    });
    const unmount2 = nav2.mount();
    try {
      nav2.selectSession("node-a", "sess-1");
      const keyFromSecondLoad = nav2.currentStep!.key;
      expect(keyFromSecondLoad).toMatch(/^nav-[0-9a-f-]{36}$/);
      expect(keyFromSecondLoad).not.toBe(keyFromFirstLoad);

      // Push a file step on sess-1, then synthesize a mismatched history state
      // claiming that same navKey on a DIFFERENT session URL -> must NOT apply sess-1's file step.
      const fileStep = nav2.pushViewStep({
        kind: "file",
        file: {
          root: {
            nodeId: "node-a",
            nodeEpoch: "epoch-1",
            sessionId: "sess-1",
            rootKind: "session",
            projectName: null,
            bindingId: null,
            canonicalPath: "/work",
            addedAt: null,
          },
          fileKey: "k1",
          requestedPath: "/work/a.ts",
          filePath: "a.ts",
          targetLine: null,
          scrollTop: 120,
          inFileQuery: "",
          inFileMatchIndex: 0,
        },
      });

      window.history.replaceState(
        { zavodNavKey: fileStep.key },
        "",
        formatSessionHash("node-a", "sess-2"),
      );
      window.dispatchEvent(new PopStateEvent("popstate"));

      expect(restored.at(-1)).toEqual({ kind: "session", sessionId: "sess-2" });
    } finally {
      unmount2();
      app2.destroy();
    }
  });

  it("invalidates only the matching nodeEpoch for host file history steps", () => {
    const app = createAppStores({ api: createMockApi() });
    const restored: Array<{ kind: string; path: string | null; revoked: boolean }> = [];
    const nav = new SessionNavigationController(app.session, app.readingState, {
      onRestoreStep: (step) => {
        restored.push({
          kind: step.kind,
          path: step.file?.requestedPath ?? null,
          revoked: Boolean(step.revokedReason),
        });
      },
    });
    const unmount = nav.mount();
    try {
      nav.selectSession("node-a", "sess-1");
      const oldRoot = {
        nodeId: "node-a",
        nodeEpoch: "epoch-1",
        sessionId: "sess-1",
        rootKind: "host" as const,
        projectName: null,
        bindingId: null,
        canonicalPath: null,
        addedAt: null,
      };
      const newRoot = {
        ...oldRoot,
        nodeEpoch: "epoch-2",
      };

      const oldStep = nav.pushViewStep({
        kind: "file",
        file: {
          root: oldRoot,
          fileKey: "/tmp/old.txt",
          requestedPath: "/tmp/old.txt",
          filePath: "/tmp/old.txt",
          targetLine: null,
          scrollTop: 0,
          inFileQuery: "",
          inFileMatchIndex: 0,
        },
      });
      const newStep = nav.pushViewStep({
        kind: "file",
        file: {
          root: newRoot,
          fileKey: "/tmp/new.txt",
          requestedPath: "/tmp/new.txt",
          filePath: "/tmp/new.txt",
          targetLine: null,
          scrollTop: 0,
          inFileQuery: "",
          inFileMatchIndex: 0,
        },
      });

      nav.invalidateRoot(oldRoot);

      expect(nav.currentStep?.key).toBe(newStep.key);
      expect(nav.currentStep?.kind).toBe("file");
      expect(nav.currentStep?.file?.requestedPath).toBe("/tmp/new.txt");

      // Navigating back to the revoked epoch-1 step reports revocation without wiping epoch-2.
      window.history.replaceState({ zavodNavKey: oldStep.key }, "", formatSessionHash("node-a", "sess-1"));
      window.dispatchEvent(new PopStateEvent("popstate"));
      expect(restored.at(-1)).toEqual({ kind: "file", path: null, revoked: true });

      window.history.replaceState({ zavodNavKey: newStep.key }, "", formatSessionHash("node-a", "sess-1"));
      window.dispatchEvent(new PopStateEvent("popstate"));
      expect(restored.at(-1)).toEqual({ kind: "file", path: "/tmp/new.txt", revoked: false });
    } finally {
      unmount();
      app.destroy();
    }
  });
});
