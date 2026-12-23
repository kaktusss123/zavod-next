import { mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import App from "../../App.svelte";
import type { SessionSummary } from "../../gen/client.js";
import { ApiError, type ZavodApi } from "../../lib/api.js";
import { LayoutStore } from "../../stores/layout.svelte.js";
import {
  activateSession,
  createTestStores,
  flushAll,
  makeSession,
} from "./shellFixtures.js";

function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function makeSummary(overrides: Partial<SessionSummary> = {}): SessionSummary {
  return {
    id: "sess-1",
    nodeId: "node-local",
    title: "Task",
    harness: "codex",
    status: "idle",
    queuePaused: false,
    hasUncertain: false,
    pendingDialogsCount: 0,
    queuedCount: 0,
    archive: { revision: 1, requiresConfirmation: false },
    projectCount: 1,
    firstProjectName: "zavod",
    createdAt: "2026-12-06T00:00:00Z",
    updatedAt: "2026-12-06T00:00:00Z",
    ...overrides,
  };
}

function makeResultSummary(id: string, updatedAt: string, overrides: Partial<SessionSummary> = {}): SessionSummary {
  return makeSummary({
    id,
    title: `Ready ${id}`,
    status: "idle",
    updatedAt,
    result: { turnId: `turn-${id}`, status: "completed", text: `Done ${id}` },
    ...overrides,
  });
}

function stubNavigatorPlatform(platform: string, userAgent: string): () => void {
  const origPlatform = Object.getOwnPropertyDescriptor(Navigator.prototype, "platform");
  const origUA = Object.getOwnPropertyDescriptor(Navigator.prototype, "userAgent");
  Object.defineProperty(Navigator.prototype, "platform", {
    configurable: true,
    get: () => platform,
  });
  Object.defineProperty(Navigator.prototype, "userAgent", {
    configurable: true,
    get: () => userAgent,
  });
  return () => {
    if (origPlatform) Object.defineProperty(Navigator.prototype, "platform", origPlatform);
    if (origUA) Object.defineProperty(Navigator.prototype, "userAgent", origUA);
  };
}

describe("Inbox productivity workflow (Cmd+Enter, Cmd+E, optimistic status, archive auto-close, background draft)", () => {
  let host: HTMLDivElement;
  let restorePlatform: () => void;

  beforeEach(() => {
    restorePlatform = stubNavigatorPlatform(
      "MacIntel",
      "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7)",
    );
    host = document.createElement("div");
    document.body.appendChild(host);
    window.history.replaceState(null, "", "/");
  });

  afterEach(() => {
    host.remove();
    restorePlatform();
    vi.restoreAllMocks();
    window.localStorage?.clear();
  });

  it("turns a ready session green immediately on Cmd+Enter, advances across inbox order with wrap-around to home, and paints failed sends red", async () => {
    const req1 = deferred<Awaited<ReturnType<ZavodApi["submitInput"]>>>();
    const req2 = deferred<Awaited<ReturnType<ZavodApi["submitInput"]>>>();
    const submitInput = vi
      .fn<ZavodApi["submitInput"]>()
      .mockReturnValueOnce(req1.promise)
      .mockReturnValueOnce(req2.promise);

    const stores = createTestStores({ submitInput });
    stores.shell.sessionsByNode = {
      "node-local": [
        makeSummary({
          id: "err-1",
          title: "Errored task",
          status: "error",
          updatedAt: "2026-12-06T03:00:00Z",
        }),
        makeSummary({
          id: "wait-1",
          title: "Waiting task",
          status: "waiting_input",
          pendingDialogsCount: 1,
          updatedAt: "2026-12-06T02:30:00Z",
        }),
        makeResultSummary("ready-a", "2026-12-06T02:00:00Z"),
        makeResultSummary("ready-b", "2026-12-06T01:00:00Z"),
        makeResultSummary("ready-snoozed", "2026-12-06T01:30:00Z"),
        makeSummary({
          id: "calm-1",
          title: "Calm task",
          status: "idle",
          updatedAt: "2026-12-06T00:30:00Z",
        }),
      ],
    };
    stores.snooze.snoozeForever("node-local", "ready-snoozed");

    // Start on ready-a (not at top: err-1 and wait-1 sit above it, ready-b sits below it)
    activateSession(stores, [], { id: "ready-a", status: "idle" });

    const layout = new LayoutStore({ viewportWidth: 1365, storage: null });
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();
      const ta = host.querySelector<HTMLTextAreaElement>('textarea[aria-label="Message to agent"]')!;
      expect(
        host.querySelector('[data-testid="session-card-node-local-ready-a"]')?.getAttribute("data-tone"),
      ).toBe("result");

      // Cmd+Enter on ready-a immediately turns it green (before HTTP resolves) and advances to ready-b (next below)
      ta.focus();
      ta.value = "Ship ready-a";
      ta.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      ta.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", metaKey: true, bubbles: true, cancelable: true }));
      await flushAll();

      expect(submitInput).toHaveBeenCalledTimes(1);
      expect(submitInput.mock.calls[0][1]).toBe("ready-a");
      expect(stores.session.activeSessionId).toBe("ready-b");
      expect(
        host.querySelector('[data-testid="session-card-node-local-ready-a"]')?.getAttribute("data-tone"),
      ).toBe("running");

      // Load ready-b snapshot and Cmd+Enter -> wraps around to top inbox item err-1 (skipping snoozed & calm)
      stores.session.loading = false;
      stores.session.resyncing = false;
      stores.session.subscriptionError = null;
      activateSession(stores, [], { id: "ready-b", status: "idle" });
      await flushAll();
      ta.focus();
      ta.value = "Ship ready-b";
      ta.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      ta.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", metaKey: true, bubbles: true, cancelable: true }));
      await flushAll();

      expect(submitInput).toHaveBeenCalledTimes(2);
      expect(submitInput.mock.calls[1][1]).toBe("ready-b");
      expect(stores.session.activeSessionId).toBe("err-1");
      expect(
        host.querySelector('[data-testid="session-card-node-local-ready-b"]')?.getAttribute("data-tone"),
      ).toBe("running");

      // If ready-a's background HTTP request fails, its card turns red (error) and preserves the draft text
      req1.reject(new ApiError(500, "internal_error", "Backend exploded"));
      await flushAll();
      expect(
        host.querySelector('[data-testid="session-card-node-local-ready-a"]')?.getAttribute("data-tone"),
      ).toBe("error");
      expect(stores.composer.getDraft("node-local", "ready-a").text).toBe("Ship ready-a");

      // Resolve ready-b normally
      req2.resolve({
        commandId: submitInput.mock.calls[1][2],
        mode: "send",
        accepted: true,
        replayed: false,
        deliveryState: "dispatching",
      });
      await flushAll();
    } finally {
      unmount(component);
    }
  });

  it("does not stop or advance on Cmd+Enter when busy with empty field", async () => {
    const stopSession = vi.fn<ZavodApi["stopSession"]>();
    const stores = createTestStores({ stopSession });
    stores.shell.sessionsByNode = {
      "node-local": [
        makeSummary({ id: "run-1", status: "running", updatedAt: "2026-12-06T02:00:00Z" }),
        makeResultSummary("ready-next", "2026-12-06T01:00:00Z"),
      ],
    };
    activateSession(stores, [], { id: "run-1", status: "running" });

    const layout = new LayoutStore({ viewportWidth: 1365, storage: null });
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();
      const ta = host.querySelector<HTMLTextAreaElement>('textarea[aria-label="Message to agent"]')!;
      ta.focus();
      ta.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", metaKey: true, bubbles: true, cancelable: true }));
      await flushAll();
      expect(stopSession).not.toHaveBeenCalled();
      expect(stores.session.activeSessionId).toBe("run-1");
    } finally {
      unmount(component);
    }
  });

  it("advances from the current inbox position when snoozing from the header", async () => {
    const stores = createTestStores();
    stores.shell.sessionsByNode = {
      "node-local": [
        makeResultSummary("first", "2026-12-06T03:00:00Z"),
        makeResultSummary("current", "2026-12-06T02:00:00Z"),
        makeResultSummary("next", "2026-12-06T01:00:00Z"),
      ],
    };
    activateSession(stores, [], { id: "current", status: "idle" });
    const layout = new LayoutStore({ viewportWidth: 1365, storage: null });
    const component = mount(App, { target: host, props: { stores, layout, autoStart: false } });
    try {
      await flushAll();
      host.querySelector<HTMLButtonElement>('[data-testid="session-title-menu-trigger"]')!.click();
      await flushAll();
      document.body.querySelector<HTMLButtonElement>('[data-testid="session-header-snooze-btn"]')!.click();
      await flushAll();
      document.body.querySelector<HTMLButtonElement>('[data-testid="session-header-snooze-forever-btn"]')!.click();
      await flushAll();
      expect(stores.snooze.get("node-local", "current")).toEqual({ kind: "forever" });
      expect(stores.session.activeSessionId).toBe("next");
    } finally {
      unmount(component);
      stores.destroy();
    }
  });

  it.each([
    { target: "background", advance: true, expected: "current" },
    { target: "current", advance: false, expected: "current" },
    { target: "current", advance: true, expected: null },
  ])("snoozes the $target card with auto-advance $advance", async ({ target, advance, expected }) => {
    const stores = createTestStores();
    stores.preferences.setArchiveAutoAdvance(advance);
    stores.shell.sessionsByNode = {
      "node-local": [makeSummary({ id: "current" }), makeSummary({ id: "background" })],
    };
    activateSession(stores, [], { id: "current", status: "idle" });
    const layout = new LayoutStore({ viewportWidth: 1365, storage: null });
    const component = mount(App, { target: host, props: { stores, layout, autoStart: false } });
    try {
      await flushAll();
      host.querySelector<HTMLButtonElement>(`[data-testid="session-snooze-btn-node-local-${target}"]`)!.click();
      await flushAll();
      document.body.querySelector<HTMLButtonElement>('[data-testid="session-snooze-menu"] button[data-snooze-preset]')!.click();
      await flushAll();
      expect(stores.snooze.get("node-local", target)?.kind).toBe("timed");
      expect(stores.session.activeSessionId).toBe(expected);
    } finally {
      unmount(component);
      stores.destroy();
    }
  });

  it("archives active session via Cmd+E (advancing immediately), preserves active view when archiving a background card, and surfaces block notices", async () => {
    const patchReq = deferred<Awaited<ReturnType<ZavodApi["patchSession"]>>>();
    const patchSession = vi
      .fn<ZavodApi["patchSession"]>()
      .mockReturnValueOnce(patchReq.promise)
      .mockResolvedValue({
        ...makeSession({ id: "ready-1", archivedAt: "2026-12-06T04:00:00Z" }),
        archiveRevision: 9,
      });

    const stores = createTestStores({ patchSession });
    stores.shell.sessionsByNode = {
      "node-local": [
        makeResultSummary("ready-1", "2026-12-06T02:00:00Z"),
        makeResultSummary("ready-2", "2026-12-06T01:00:00Z"),
        makeSummary({
          id: "run-1",
          title: "Running",
          status: "running",
          archive: { revision: 1, requiresConfirmation: false, blockedBy: "running" },
        }),
      ],
    };
    activateSession(stores, [], { id: "ready-1", status: "idle" });

    const layout = new LayoutStore({ viewportWidth: 1365, storage: null });
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();

      // Archiving a background card via sidebar button does NOT switch away from active ready-1
      host
        .querySelector<HTMLButtonElement>('[data-testid="session-archive-btn-node-local-ready-2"]')!
        .click();
      await flushAll();
      expect(stores.session.activeSessionId).toBe("ready-1");
      // Background card optimistically disappears from active list before PATCH resolves
      expect(host.querySelector('[data-testid="session-card-node-local-ready-2"]')).toBeNull();
      patchReq.resolve({
        ...makeSession({ id: "ready-2", archivedAt: "2026-12-06T04:00:00Z" }),
        archiveRevision: 8,
      });
      await flushAll();

      // Cmd+E from inside composer textarea archives active ready-1 and advances immediately to home (no inbox items left)
      const ta = host.querySelector<HTMLTextAreaElement>('textarea[aria-label="Message to agent"]')!;
      ta.focus();
      window.dispatchEvent(new KeyboardEvent("keydown", { key: "e", code: "KeyE", metaKey: true, bubbles: true, cancelable: true }));
      await flushAll();
      expect(patchSession).toHaveBeenCalledTimes(2);
      expect(stores.session.activeSessionId).toBeNull();
      expect(host.querySelector('[data-testid="session-card-node-local-ready-1"]')).toBeNull();

      // Cmd+E on a blocked running session shows a clear notice and does not archive
      activateSession(stores, [], { id: "run-1", status: "running" });
      await flushAll();
      window.dispatchEvent(new KeyboardEvent("keydown", { key: "e", code: "KeyE", metaKey: true, bubbles: true, cancelable: true }));
      await flushAll();
      expect(patchSession).toHaveBeenCalledTimes(2);
      expect(stores.session.activeSessionId).toBe("run-1");
      expect(host.querySelector('[data-testid="navigation-notice"]')?.textContent).toContain("Нельзя скрыть в архив");
    } finally {
      unmount(component);
    }
  });

  it("unarchives immediately, turns green, and closes the archive drawer when sending in an archived session, and selects the session on restore click", async () => {
    const submitReq = deferred<Awaited<ReturnType<ZavodApi["submitInput"]>>>();
    const submitInput = vi.fn<ZavodApi["submitInput"]>().mockReturnValue(submitReq.promise);
    const patchSession = vi.fn<ZavodApi["patchSession"]>().mockResolvedValue({
      ...makeSession({ id: "arch-2", archivedAt: undefined }),
      archiveRevision: 10,
    });

    const stores = createTestStores({ submitInput, patchSession });
    stores.shell.sessionsByNode = {
      "node-local": [
        makeSummary({
          id: "arch-1",
          title: "Archived One",
          archivedAt: "2026-12-06T01:00:00Z",
        }),
        makeSummary({
          id: "arch-2",
          title: "Archived Two",
          archivedAt: "2026-12-06T00:30:00Z",
        }),
      ],
    };
    stores.archive.archiveOpen = true;
    stores.archive.archiveExpanded = true;
    activateSession(stores, [], { id: "arch-1", status: "idle", archivedAt: "2026-12-06T01:00:00Z" });

    const layout = new LayoutStore({ viewportWidth: 1365, storage: null });
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();
      expect(stores.archive.archiveOpen).toBe(true);

      // Sending a message in archived arch-1 immediately unarchives it as green and closes the archive drawer
      const ta = host.querySelector<HTMLTextAreaElement>('textarea[aria-label="Message to agent"]')!;
      ta.focus();
      ta.value = "Wake up from archive";
      ta.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      ta.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
      await flushAll();

      expect(stores.archive.archiveOpen).toBe(false);
      expect(stores.archive.archiveExpanded).toBe(false);
      const unarchivedCard = host.querySelector('[data-testid="session-card-node-local-arch-1"]');
      expect(unarchivedCard).not.toBeNull();
      expect(unarchivedCard?.getAttribute("data-tone")).toBe("running");

      submitReq.resolve({
        commandId: submitInput.mock.calls[0][2],
        mode: "send",
        accepted: true,
        replayed: false,
        deliveryState: "dispatching",
      });
      await flushAll();

      // Re-open archive and click restore arrow on arch-2 -> closes archive drawer and selects arch-2 in center pane
      host.querySelector<HTMLButtonElement>('[data-testid="archive-group-toggle"]')!.click();
      await flushAll();
      expect(stores.archive.archiveOpen).toBe(true);
      host
        .querySelector<HTMLButtonElement>('[data-testid="session-restore-btn-node-local-arch-2"]')!
        .click();
      await flushAll();

      expect(stores.archive.archiveOpen).toBe(false);
      expect(stores.session.activeSessionId).toBe("arch-2");
    } finally {
      unmount(component);
    }
  });

  it("shows a new session card immediately as calm gray on draft Cmd+Enter, clears the form for batch creation, turns green once accepted, and surfaces failures as red", async () => {
    const create1 = deferred<Awaited<ReturnType<ZavodApi["createSession"]>>>();
    const input1 = deferred<Awaited<ReturnType<ZavodApi["submitInput"]>>>();
    const create2 = deferred<Awaited<ReturnType<ZavodApi["createSession"]>>>();

    const createSession = vi
      .fn<ZavodApi["createSession"]>()
      .mockReturnValueOnce(create1.promise)
      .mockReturnValueOnce(create2.promise);
    const submitInput = vi
      .fn<ZavodApi["submitInput"]>()
      .mockReturnValueOnce(input1.promise);

    const stores = createTestStores({ createSession, submitInput });
    stores.shell.sessionsByNode = { "node-local": [] };
    stores.firstSend.setNodeId("node-local");
    stores.firstSend.setHarness("codex");
    stores.firstSend.setPermissionMode("workspace-write");

    const layout = new LayoutStore({ viewportWidth: 1365, storage: null });
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();
      const ta = host.querySelector<HTMLTextAreaElement>('textarea[aria-label="Message to agent"]')!;
      ta.focus();
      ta.value = "First background task";
      ta.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();

      // Cmd+Enter on draft spawns background launch: card appears immediately as calm (gray), form clears, stays on home
      ta.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", metaKey: true, bubbles: true, cancelable: true }));
      await flushAll();

      expect(stores.session.activeSessionId).toBeNull();
      expect(ta.value).toBe("");
      expect(createSession).toHaveBeenCalledTimes(1);
      const firstPendingId = stores.firstSend.backgroundLaunches[0]!.createCommandId;
      const firstCard = () =>
        host.querySelector(`[data-testid="session-card-node-local-__zavod_pending_launch__:${firstPendingId}"]`);
      expect(firstCard()).not.toBeNull();
      expect(firstCard()?.getAttribute("data-tone")).toBe("calm");

      // Immediately queue a second task while the first is still creating
      ta.value = "Second failing task";
      ta.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      ta.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", metaKey: true, bubbles: true, cancelable: true }));
      await flushAll();
      expect(createSession).toHaveBeenCalledTimes(2);
      expect(ta.value).toBe("");
      const secondPendingId = stores.firstSend.backgroundLaunches[0]!.createCommandId;

      // Resolve create1 + shell.snapshot -> seamless handoff to real card (still calm until input accepted)
      create1.resolve({
        commandId: firstPendingId,
        session: makeSession({ id: "bg-sess-1", title: "First background task", status: "idle" }),
        created: true,
      });
      await flushAll();
      stores.shell.handleFrame({
        type: "shell.snapshot",
        nodeId: "node-local",
        nodeEpoch: "epoch-1",
        seq: 10,
        items: [makeSummary({ id: "bg-sess-1", title: "First background task", status: "idle" })],
      });
      await flushAll();
      expect(firstCard()).toBeNull();
      expect(
        host.querySelector('[data-testid="session-card-node-local-bg-sess-1"]')?.getAttribute("data-tone"),
      ).toBe("calm");

      // Once input1 is accepted by the harness (dispatching), card turns green immediately
      input1.resolve({
        commandId: submitInput.mock.calls[0][2],
        mode: "send",
        accepted: true,
        replayed: false,
        deliveryAttemptId: "att-bg-1",
        deliveryState: "dispatching",
      });
      await flushAll();
      expect(
        host.querySelector('[data-testid="session-card-node-local-bg-sess-1"]')?.getAttribute("data-tone"),
      ).toBe("running");

      // Fail create2 -> second card turns red with Retry and Dismiss buttons without clobbering a new draft
      ta.value = "Third draft in progress";
      ta.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      create2.reject(new ApiError(500, "internal_error", "Worktree failed"));
      await flushAll();
      const secondCard = host.querySelector(
        `[data-testid="session-card-node-local-__zavod_pending_launch__:${secondPendingId}"]`,
      );
      expect(secondCard?.getAttribute("data-tone")).toBe("error");
      expect(host.querySelector(`[data-testid="pending-launch-retry-${secondPendingId}"]`)).not.toBeNull();
      expect(ta.value).toBe("Third draft in progress");

      // Dismissing removes the failed synthetic card cleanly
      host.querySelector<HTMLButtonElement>(`[data-testid="pending-launch-dismiss-${secondPendingId}"]`)!.click();
      await flushAll();
      expect(
        host.querySelector(`[data-testid="session-card-node-local-__zavod_pending_launch__:${secondPendingId}"]`),
      ).toBeNull();
    } finally {
      unmount(component);
    }
  });

  it("unfreezes backgrounded sessions on shell.delta after two-phase dispatching Cmd+Enter", async () => {
    const req1 = deferred<Awaited<ReturnType<ZavodApi["submitInput"]>>>();
    const submitInput = vi
      .fn<ZavodApi["submitInput"]>()
      .mockReturnValueOnce(req1.promise);

    const stores = createTestStores({ submitInput });
    stores.shell.handleFrame({
      type: "shell.snapshot",
      nodeId: "node-local",
      nodeEpoch: "epoch-1",
      seq: 10,
      items: [
        makeResultSummary("s1", "2026-12-06T00:05:00Z"),
        makeResultSummary("s2", "2026-12-06T00:04:00Z"),
      ],
    });
    activateSession(stores, [], { id: "s1", title: "Ready s1", status: "idle" });

    const layout = new LayoutStore({ viewportWidth: 1365, storage: null });
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();

      const ta = host.querySelector<HTMLTextAreaElement>('textarea[aria-label="Message to agent"]')!;
      ta.value = "Follow up on s1";
      ta.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();

      ta.dispatchEvent(
        new KeyboardEvent("keydown", { key: "Enter", metaKey: true, bubbles: true, cancelable: true }),
      );
      await flushAll();

      expect(stores.session.activeSessionId).toBe("s2");
      expect(
        host.querySelector('[data-testid="session-card-node-local-s1"]')?.getAttribute("data-tone"),
      ).toBe("running");

      // Phase 1 resolves with dispatching while user is on s2
      req1.resolve({
        commandId: submitInput.mock.calls[0][2],
        mode: "send",
        accepted: true,
        replayed: false,
        deliveryAttemptId: "att-s1-2",
        deliveryState: "dispatching",
      });
      await flushAll();
      expect(
        host.querySelector('[data-testid="session-card-node-local-s1"]')?.getAttribute("data-tone"),
      ).toBe("running");

      // Server emits delivery-blocked delta -> stays green via authoritative blockedBy
      stores.shell.handleFrame({
        type: "shell.delta",
        nodeId: "node-local",
        nodeEpoch: "epoch-1",
        seq: 11,
        removedIds: [],
        upserts: [
          makeResultSummary("s1", "2026-12-06T00:05:01Z", {
            archive: { revision: 11, requiresConfirmation: false, blockedBy: "delivery" },
          }),
        ],
      });
      await flushAll();
      expect(
        host.querySelector('[data-testid="session-card-node-local-s1"]')?.getAttribute("data-tone"),
      ).toBe("running");

      // Phase-2 error delta must turn s1 red (never frozen green)
      stores.shell.handleFrame({
        type: "shell.delta",
        nodeId: "node-local",
        nodeEpoch: "epoch-1",
        seq: 12,
        removedIds: [],
        upserts: [
          makeSummary({
            id: "s1",
            title: "Ready s1",
            status: "error",
            archive: { revision: 12, requiresConfirmation: false },
            updatedAt: "2026-12-06T00:05:02Z",
          }),
        ],
      });
      await flushAll();
      expect(
        host.querySelector('[data-testid="session-card-node-local-s1"]')?.getAttribute("data-tone"),
      ).toBe("error");

      // Subsequent completion delta turns s1 blue (`result`) and makes it eligible for inbox advance again
      stores.shell.handleFrame({
        type: "shell.delta",
        nodeId: "node-local",
        nodeEpoch: "epoch-1",
        seq: 13,
        removedIds: [],
        upserts: [
          makeResultSummary("s1", "2026-12-06T00:05:05Z", {
            result: { turnId: "turn-s1-new", status: "completed", text: "Done s1b" },
            archive: { revision: 13, requiresConfirmation: false },
          }),
        ],
      });
      await flushAll();
      expect(
        host.querySelector('[data-testid="session-card-node-local-s1"]')?.getAttribute("data-tone"),
      ).toBe("result");
    } finally {
      unmount(component);
    }
  });

  it("does not archive on Ctrl+E on macOS so native line-end editing stays intact", async () => {
    const patchSession = vi
      .fn<ZavodApi["patchSession"]>()
      .mockResolvedValue(makeSession({ id: "s1", archivedAt: "2026-12-06T02:00:00Z", archiveRevision: 11 }));

    const stores = createTestStores({ patchSession });
    stores.shell.sessionsByNode = {
      "node-local": [makeResultSummary("s1", "2026-12-06T00:05:00Z")],
    };
    activateSession(stores, [], { id: "s1", title: "Ready s1", status: "idle" });

    const layout = new LayoutStore({ viewportWidth: 1365, storage: null });
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();

      const ta = host.querySelector<HTMLTextAreaElement>('textarea[aria-label="Message to agent"]')!;
      ta.focus();
      const ctrlE = new KeyboardEvent("keydown", {
        key: "e",
        code: "KeyE",
        ctrlKey: true,
        bubbles: true,
        cancelable: true,
      });
      ta.dispatchEvent(ctrlE);
      await flushAll();

      expect(ctrlE.defaultPrevented).toBe(false);
      expect(patchSession).not.toHaveBeenCalled();
      expect(stores.session.activeSessionId).toBe("s1");
    } finally {
      unmount(component);
    }
  });

  it("issues a fresh commandId when retrying a background launch after not_sent and hides Retry on uncertain delivery", async () => {
    const createSession = vi
      .fn<ZavodApi["createSession"]>()
      .mockImplementationOnce(async (_n, cmdId) => ({
        commandId: cmdId,
        session: makeSession({ id: "bg-retry", title: "Retry task", status: "idle" }),
        created: true,
      }))
      .mockImplementationOnce(async (_n, cmdId) => ({
        commandId: cmdId,
        session: makeSession({ id: "bg-uncertain", title: "Uncertain task", status: "idle" }),
        created: true,
      }));
    const submitInput = vi
      .fn<ZavodApi["submitInput"]>()
      .mockImplementationOnce(async (_n, _s, cmdId) => ({
        commandId: cmdId,
        mode: "send",
        accepted: true,
        replayed: false,
        deliveryAttemptId: "att-fail",
        deliveryState: "not_sent",
      }))
      .mockImplementationOnce(async (_n, _s, cmdId) => ({
        commandId: cmdId,
        mode: "send",
        accepted: true,
        replayed: false,
        deliveryAttemptId: "att-ok",
        deliveryState: "dispatching",
      }))
      .mockImplementationOnce(async (_n, _s, cmdId) => ({
        commandId: cmdId,
        mode: "send",
        accepted: true,
        replayed: false,
        deliveryAttemptId: "att-unc",
        deliveryState: "uncertain",
      }));

    const stores = createTestStores({ createSession, submitInput });
    stores.firstSend.setNodeId("node-local");
    const layout = new LayoutStore({ viewportWidth: 1365, storage: null });
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();
      const ta = host.querySelector<HTMLTextAreaElement>('textarea[aria-label="Message to agent"]')!;
      ta.focus();
      ta.value = "Retry task";
      ta.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();

      ta.dispatchEvent(
        new KeyboardEvent("keydown", { key: "Enter", metaKey: true, bubbles: true, cancelable: true }),
      );
      await flushAll();

      // Server emits shell.delta with status: "error" for bg-retry (real server behavior on not_sent);
      // the background launch error alert and Retry button MUST stay visible rather than being auto-dismissed.
      stores.shell.handleFrame({
        type: "shell.snapshot",
        nodeId: "node-local",
        nodeEpoch: "epoch-1",
        seq: 10,
        items: [
          makeSummary({
            id: "bg-retry",
            title: "Retry task",
            status: "error",
            updatedAt: "2026-12-06T00:05:00Z",
          }),
        ],
      });
      await flushAll();

      const retryCmdId = stores.firstSend.backgroundLaunches[0]!.createCommandId;
      expect(submitInput).toHaveBeenCalledTimes(1);
      const firstInputCmdId = submitInput.mock.calls[0][2];
      const retryBtn = host.querySelector<HTMLButtonElement>(
        `[data-testid="pending-launch-retry-${retryCmdId}"]`,
      );
      expect(retryBtn).not.toBeNull();

      // Clicking Retry must reuse the created session and send a NEW commandId
      retryBtn!.click();
      await flushAll();
      expect(createSession).toHaveBeenCalledTimes(1);
      expect(submitInput).toHaveBeenCalledTimes(2);
      expect(submitInput.mock.calls[1][2]).not.toBe(firstInputCmdId);

      // Now trigger a second background launch whose input ends in deliveryState: "uncertain"
      ta.value = "Uncertain task";
      ta.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      ta.dispatchEvent(
        new KeyboardEvent("keydown", { key: "Enter", metaKey: true, bubbles: true, cancelable: true }),
      );
      await flushAll();

      const uncertainLaunch = stores.firstSend.backgroundLaunches.find(
        (item) => item.text === "Uncertain task",
      )!;
      expect(
        host.querySelector(`[data-testid="pending-launch-error-${uncertainLaunch.createCommandId}"]`),
      ).not.toBeNull();
      // Blind Retry MUST be hidden for uncertain delivery; only Dismiss is offered
      expect(
        host.querySelector(`[data-testid="pending-launch-retry-${uncertainLaunch.createCommandId}"]`),
      ).toBeNull();
      expect(
        host.querySelector(`[data-testid="pending-launch-dismiss-${uncertainLaunch.createCommandId}"]`),
      ).not.toBeNull();
    } finally {
      unmount(component);
    }
  });

  it("keeps an errored session green across HTTP dispatching handoff and supports Ctrl+E/Ctrl+Enter on non-Mac", async () => {
    const restoreLinux = stubNavigatorPlatform(
      "Linux x86_64",
      "Mozilla/5.0 (X11; Linux x86_64)",
    );
    const req1 = deferred<Awaited<ReturnType<ZavodApi["submitInput"]>>>();
    const submitInput = vi
      .fn<ZavodApi["submitInput"]>()
      .mockReturnValueOnce(req1.promise);
    const patchSession = vi
      .fn<ZavodApi["patchSession"]>()
      .mockResolvedValue(
        makeSession({ id: "s2", archivedAt: "2026-12-06T02:00:00Z", archiveRevision: 11 }),
      );

    const stores = createTestStores({ submitInput, patchSession });
    stores.shell.handleFrame({
      type: "shell.snapshot",
      nodeId: "node-local",
      nodeEpoch: "epoch-1",
      seq: 10,
      items: [
        makeSummary({
          id: "err-1",
          title: "Errored task",
          status: "error",
          updatedAt: "2026-12-06T03:00:00Z",
        }),
        makeResultSummary("s2", "2026-12-06T02:00:00Z"),
      ],
    });
    activateSession(stores, [], { id: "err-1", title: "Errored task", status: "error" });

    const layout = new LayoutStore({ viewportWidth: 1365, storage: null });
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();
      const ta = host.querySelector<HTMLTextAreaElement>('textarea[aria-label="Message to agent"]')!;
      ta.focus();
      ta.value = "Retry errored task";
      ta.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();

      // On Linux/Windows, Ctrl+Enter sends and advances to s2
      ta.dispatchEvent(
        new KeyboardEvent("keydown", { key: "Enter", ctrlKey: true, bubbles: true, cancelable: true }),
      );
      await flushAll();
      expect(stores.session.activeSessionId).toBe("s2");
      expect(
        host.querySelector('[data-testid="session-card-node-local-err-1"]')?.getAttribute("data-tone"),
      ).toBe("running");

      // Phase 1 resolves with dispatching before shell.delta arrives: err-1 MUST stay green (not snap back to error)
      req1.resolve({
        commandId: submitInput.mock.calls[0][2],
        mode: "send",
        accepted: true,
        replayed: false,
        deliveryAttemptId: "att-err-1",
        deliveryState: "dispatching",
      });
      await flushAll();
      expect(
        host.querySelector('[data-testid="session-card-node-local-err-1"]')?.getAttribute("data-tone"),
      ).toBe("running");

      // Deliver s2's snapshot (as WS would after selecting s2) and press Ctrl+E on Linux/Windows
      activateSession(stores, [], { id: "s2", title: "Ready s2", status: "idle" });
      await flushAll();
      const ta2 = host.querySelector<HTMLTextAreaElement>('textarea[aria-label="Message to agent"]')!;
      ta2.focus();
      ta2.dispatchEvent(
        new KeyboardEvent("keydown", { key: "e", code: "KeyE", ctrlKey: true, bubbles: true, cancelable: true }),
      );
      await flushAll();
      expect(patchSession).toHaveBeenCalledTimes(1);
      expect(stores.session.activeSessionId).toBeNull();
    } finally {
      unmount(component);
      restoreLinux();
    }
  });

  it("does not advance to the next inbox session when archiveAutoAdvance is disabled (direct and guarded archive)", async () => {
    const patchSession = vi
      .fn<ZavodApi["patchSession"]>()
      .mockImplementation(async (_nodeId, sessionId) =>
        makeSession({
          id: sessionId,
          archivedAt: "2026-12-06T03:00:00Z",
          archiveRevision: 11,
        }),
      );

    const stores = createTestStores({ patchSession });
    stores.preferences.setArchiveAutoAdvance(false);
    stores.shell.handleFrame({
      type: "shell.snapshot",
      nodeId: "node-local",
      nodeEpoch: "epoch-1",
      seq: 10,
      items: [
        makeSummary({
          id: "s-direct",
          title: "Direct archive",
          status: "idle",
          updatedAt: "2026-12-06T03:00:00Z",
        }),
        makeSummary({
          id: "s-guarded",
          title: "Guarded archive",
          status: "idle",
          queuePaused: true,
          queuedCount: 1,
          archive: {
            revision: 1,
            requiresConfirmation: true,
          },
          updatedAt: "2026-12-06T02:30:00Z",
        }),
        makeResultSummary("s-next", "2026-12-06T02:00:00Z"),
      ],
    });
    activateSession(stores, [], { id: "s-direct", title: "Direct archive", status: "idle" });

    const layout = new LayoutStore({ viewportWidth: 1365, storage: null });
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();
      // 1. Direct archive with archiveAutoAdvance=false must stay on s-direct.
      const directArchiveBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="session-archive-btn-node-local-s-direct"]',
      )!;
      directArchiveBtn.click();
      await flushAll();
      expect(patchSession).toHaveBeenCalledTimes(1);
      expect(stores.session.activeSessionId).toBe("s-direct");

      // 2. Guarded archive confirm with archiveAutoAdvance=false must stay on s-guarded.
      activateSession(stores, [], {
        id: "s-guarded",
        title: "Guarded archive",
        status: "idle",
        queuePaused: true,
      });
      await flushAll();
      const guardedArchiveBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="session-archive-btn-node-local-s-guarded"]',
      )!;
      guardedArchiveBtn.click();
      await flushAll();
      const confirmBtn = document.querySelector<HTMLButtonElement>(
        '[data-testid="archive-confirm-submit-btn"]',
      )!;
      confirmBtn.click();
      await flushAll();
      expect(patchSession).toHaveBeenCalledTimes(2);
      expect(stores.session.activeSessionId).toBe("s-guarded");
    } finally {
      unmount(component);
    }
  });
});
