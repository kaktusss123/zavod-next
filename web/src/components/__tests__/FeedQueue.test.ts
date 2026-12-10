import { mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import App from "../../App.svelte";
import type {
  QueuedMessage,
  Session,
  StreamEvent,
} from "../../gen/client.js";
import { ApiError, type ZavodApi } from "../../lib/api.js";
import type { AppStores } from "../../stores/app.svelte.js";
import { LayoutStore } from "../../stores/layout.svelte.js";
import StreamFeed from "../feed/StreamFeed.svelte";
import {
  installReadingGeometryMock,
  type ReadingGeometryMock,
} from "./readingGeometryMock.js";
import {
  createTestStores,
  flushAll,
  makeRootStream,
  makeSession,
} from "./shellFixtures.js";

function makeQueued(overrides: Partial<QueuedMessage> = {}): QueuedMessage {
  return {
    id: "q-1",
    sessionId: "sess-1",
    position: 1,
    intakeCommandId: "cmd-q-1",
    version: 1,
    text: "После проверки добавь тест на возврат выделения",
    state: "queued",
    createdAt: "2026-12-06T00:00:01Z",
    updatedAt: "2026-12-06T00:00:01Z",
    ...overrides,
  };
}

function setDesktopPointer(): void {
  window.matchMedia = ((query: string) => ({
    matches: query.includes("fine") || query.includes("hover: hover"),
    media: query,
    onchange: null,
    addListener: () => {},
    removeListener: () => {},
    addEventListener: () => {},
    removeEventListener: () => {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
}

function dispatchPointerDown(el: Element): void {
  const ev =
    typeof PointerEvent === "function"
      ? new PointerEvent("pointerdown", { bubbles: true, cancelable: true, pointerId: 1 })
      : new MouseEvent("pointerdown", { bubbles: true, cancelable: true });
  el.dispatchEvent(ev);
}

async function deliverSnapshot(
  stores: AppStores,
  subId: string,
  opts: {
    nodeId?: string;
    session?: Partial<Session>;
    events?: StreamEvent[];
    queue?: QueuedMessage[];
    seq?: number;
  } = {},
): Promise<void> {
  const nodeId = opts.nodeId ?? "node-local";
  const session = makeSession(opts.session);
  stores.session.handleFrame({
    type: "session.snapshot",
    subId,
    nodeId,
    sessionId: session.id,
    nodeEpoch: "epoch-1",
    seq: opts.seq ?? 1,
    state: {
      session,
      streams: [makeRootStream({ sessionId: session.id })],
      events: opts.events ?? [],
      queue: opts.queue ?? [],
      dialogs: [],
      projects: [],
      sandboxRestartRequired: false,
    },
  });
  await flushAll();
}

async function openWithSnapshot(
  stores: AppStores,
  opts: {
    nodeId?: string;
    session?: Partial<Session>;
    events?: StreamEvent[];
    queue?: QueuedMessage[];
    seq?: number;
  } = {},
): Promise<string> {
  const nodeId = opts.nodeId ?? "node-local";
  const session = makeSession(opts.session);
  const subId = stores.session.open(nodeId, session.id);
  await deliverSnapshot(stores, subId, { ...opts, nodeId, session });
  return subId;
}

async function deliverQueueEvent(
  stores: AppStores,
  opts: {
    subId: string;
    nodeId?: string;
    sessionId: string;
    seq: number;
    payload: Extract<StreamEvent["payload"], { kind: "queue" }>;
  },
): Promise<void> {
  stores.session.handleFrame({
    type: "session.events",
    subId: opts.subId,
    nodeId: opts.nodeId ?? "node-local",
    sessionId: opts.sessionId,
    nodeEpoch: "epoch-1",
    events: [
      {
        seq: opts.seq,
        sessionId: opts.sessionId,
        streamId: "stream-root",
        createdAt: `2026-12-06T00:00:0${opts.seq}Z`,
        payload: opts.payload,
      },
    ],
  });
  await flushAll();
}

function addRemoteNode(stores: AppStores): void {
  stores.shell.nodes["node-remote"] = {
    ...stores.shell.nodes["node-local"],
    nodeId: "node-remote",
    name: "remote-box",
    role: "node",
  };
}

describe("Feed-integrated queue, guarded versioned edits/deletes, atomic promote, and Stop menu accessibility", () => {
  let host: HTMLDivElement;
  let mounted: Array<ReturnType<typeof mount>>;
  let origMatchMedia: typeof window.matchMedia | undefined;
  let geometry: ReadingGeometryMock | null = null;

  async function mountApp(stores: AppStores, viewportWidth = 1365): Promise<void> {
    const layout = new LayoutStore({ viewportWidth, storage: null });
    mounted.push(mount(App, { target: host, props: { stores, layout, autoStart: false } }));
    await flushAll();
  }

  beforeEach(() => {
    host = document.createElement("div");
    document.body.appendChild(host);
    window.history.replaceState(null, "", "/");
    mounted = [];
    origMatchMedia = window.matchMedia;
    setDesktopPointer();
    geometry = installReadingGeometryMock();
  });

  afterEach(() => {
    while (mounted.length > 0) unmount(mounted.pop()!);
    host.remove();
    geometry?.restore();
    geometry = null;
    if (origMatchMedia === undefined) {
      delete (window as { matchMedia?: typeof window.matchMedia }).matchMedia;
    } else {
      window.matchMedia = origMatchMedia;
    }
    vi.restoreAllMocks();
  });

  it("renders queue in unified feed in position order (including zero turns), hides empty pause banner, and excludes nested subagent feeds", async () => {
    const stores = createTestStores();
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    await mountApp(stores);

    // 1. Empty paused queue renders NO extra pause banner
    await openWithSnapshot(stores, {
      session: { id: "sess-empty-pause", status: "interrupted", queuePaused: true },
      queue: [],
    });
    expect(host.querySelector('[data-testid="feed-queue-paused-header"]')).toBeNull();
    expect(host.querySelector('[data-testid="queue-resume-btn"]')).toBeNull();

    // 2. Queue with zero previous turns renders inside stream-feed in position order, not inside composer-region
    await openWithSnapshot(stores, {
      session: { id: "sess-no-turns", status: "interrupted", queuePaused: true },
      queue: [
        makeQueued({ id: "q-2", sessionId: "sess-no-turns", position: 2, state: "paused", text: "Second item" }),
        makeQueued({ id: "q-1", sessionId: "sess-no-turns", position: 1, state: "paused", text: "First item" }),
      ],
    });
    const feed = host.querySelector<HTMLElement>('[data-testid="stream-feed"]')!;
    const composerRegion = host.querySelector<HTMLElement>('[data-testid="composer-region"]')!;
    expect(feed).not.toBeNull();
    expect(composerRegion.querySelector('[data-testid="feed-queue-row"]')).toBeNull();
    expect(feed.querySelector('[data-testid="feed-queue-paused-header"]')?.textContent).toContain(
      "Очередь приостановлена",
    );
    expect(feed.querySelector('[data-testid="queue-resume-btn"]')?.textContent).toContain(
      "Возобновить очередь",
    );
    const rows = Array.from(feed.querySelectorAll<HTMLElement>('[data-testid="feed-queue-row"]'));
    expect(rows.map((r) => r.dataset.queueId)).toEqual(["q-1", "q-2"]);
    expect(rows[0].textContent).toContain("First item");
    expect(rows[1].textContent).toContain("Second item");
    // Paused queue row renders as right-aligned dashed user bubble with right-aligned action row below
    expect(rows[0].className).toContain("ml-auto");
    const bubble = rows[0].querySelector<HTMLElement>('[data-queue-bubble="true"]')!;
    expect(bubble).not.toBeNull();
    expect(bubble.className).toContain("border-dashed");
    const actionsRow = rows[0].querySelector<HTMLElement>('[data-testid="queue-item-actions"]')!;
    expect(actionsRow.className).toContain("justify-end");

    // 3. Nested subagent StreamFeed never renders queue
    const nestedHost = document.createElement("div");
    document.body.appendChild(nestedHost);
    const nestedComp = mount(StreamFeed, {
      target: nestedHost,
      props: {
        nodeId: "node-local",
        sessionId: "sess-no-turns",
        streamId: "stream-sub",
        events: [],
        streams: [],
        queueFeed: {
          nodeId: "node-local",
          sessionId: "sess-no-turns",
          addressKey: "node-local::sess-no-turns",
          queueStore: stores.queue,
          queueState: stores.queue.getState("node-local", "sess-no-turns"),
          promotes: [],
          orphanedEdits: [],
          rows: [
            {
              kind: "queue_item",
              id: "__feed-queue-item-q-nested",
              item: { message: makeQueued({ id: "q-nested" }), suppressDuplicateText: false },
            },
          ],
          showPausedQueueChrome: false,
          resumeCursor: { nodeEpoch: "epoch-1", seq: 1 },
          canWrite: true,
          writeDisabledReason: null,
          canPromote: false,
          promoteDisabledReason: null,
          activeRootTurnId: null,
          restartAvailability: { allowed: true },
          restarting: false,
          resyncing: false,
          isPhone: false,
        },
        nested: true,
      },
    });
    try {
      await flushAll();
      expect(nestedHost.querySelector('[data-testid="feed-queue-row"]')).toBeNull();
    } finally {
      unmount(nestedComp);
      nestedHost.remove();
    }
  });

  it("renders attachments and distinct blocked, oversized, dispatching, uncertain statuses, and prevents duplicate text on capture", async () => {
    const stores = createTestStores();
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    await mountApp(stores);

    await openWithSnapshot(stores, {
      session: { id: "sess-states", status: "running", queuePaused: false },
      events: [
        {
          seq: 1,
          sessionId: "sess-states",
          streamId: "stream-root",
          turnId: "turn-1",
          createdAt: "2026-12-06T00:00:01Z",
          payload: {
            kind: "message",
            role: "user",
            text: "Already captured in history",
            queueMessageId: "q-captured",
            deliveryAttemptId: "att-cap",
            deliveryState: "dispatching",
          },
        },
        {
          seq: 2,
          sessionId: "sess-states",
          streamId: "stream-root",
          turnId: "turn-1",
          createdAt: "2026-12-06T00:00:02Z",
          payload: {
            kind: "message",
            role: "user",
            text: "Uncertain in history",
            queueMessageId: "q-unc-dup",
            deliveryAttemptId: "att-unc",
            deliveryState: "uncertain",
          },
        },
      ],
      queue: [
        makeQueued({
          id: "q-captured",
          sessionId: "sess-states",
          position: 1,
          state: "dispatching",
          text: "Already captured in history",
        }),
        makeQueued({
          id: "q-unc-dup",
          sessionId: "sess-states",
          position: 2,
          state: "uncertain",
          text: "Uncertain in history",
        }),
        makeQueued({
          id: "q-blocked",
          sessionId: "sess-states",
          position: 3,
          state: "blocked",
          text: "Blocked text",
          attachments: [
            {
              id: "att-1",
              name: "report.pdf",
              relativePath: "uploads/report.pdf",
              mimeType: "application/pdf",
              sizeBytes: 2048,
              createdAt: "2026-12-06T00:00:00Z",
            },
          ],
        }),
        makeQueued({
          id: "q-oversized",
          sessionId: "sess-states",
          position: 4,
          state: "oversized",
          text: "Oversized text",
        }),
      ],
    });

    const rows = Array.from(host.querySelectorAll<HTMLElement>('[data-testid="feed-queue-row"]'));
    // q-captured is deduped because history already renders it
    expect(rows.map((r) => r.dataset.queueId)).toEqual(["q-unc-dup", "q-blocked", "q-oversized"]);

    // Uncertain row stays visible without duplicating message text
    expect(rows[0].querySelector('[data-testid="queue-uncertain-dedup-note"]')).not.toBeNull();
    expect(rows[0].querySelector('[data-testid="queue-item-text"]')).toBeNull();
    expect(rows[0].querySelector('[data-testid="queue-reconcile-btn"]')).not.toBeNull();

    // Blocked row shows attachment, reason, Copy and Delete, but NO Edit
    expect(rows[1].textContent).toContain("report.pdf");
    expect(rows[1].textContent).toContain("Не прошла проверка вложения");
    expect(rows[1].querySelector('[data-testid="queue-copy-btn"]')).not.toBeNull();
    expect(rows[1].querySelector('[data-testid="queue-edit-btn"]')).toBeNull();
    expect(rows[1].querySelector('[data-testid="queue-delete-btn"]')).not.toBeNull();

    // Oversized row allows Edit and Delete
    expect(rows[2].textContent).toContain("превышает лимит размера");
    expect(rows[2].querySelector('[data-testid="queue-edit-btn"]')).not.toBeNull();
    expect(rows[2].querySelector('[data-testid="queue-delete-btn"]')).not.toBeNull();
  });

  it("uses only versioned PATCH/DELETE on guarded nodes, waits for WS confirmation, ignores lower-version replays, and explains old-node limitation without legacy fallback", async () => {
    const updateQueuedMessageVersion = vi.fn<ZavodApi["updateQueuedMessageVersion"]>(
      async (_n, _s, msgId, version, text) =>
        makeQueued({ id: msgId, version: version + 1, text }),
    );
    const deleteQueuedMessageVersion = vi.fn<ZavodApi["deleteQueuedMessageVersion"]>(
      async () => ({ ok: true }),
    );
    const resumeQueueGuarded = vi.fn<ZavodApi["resumeQueueGuarded"]>(async () => ({ ok: true }));

    const stores = createTestStores({
      updateQueuedMessageVersion,
      deleteQueuedMessageVersion,
      resumeQueueGuarded,
    });
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    await mountApp(stores);

    const subId = await openWithSnapshot(stores, {
      session: { id: "sess-1", status: "running", queuePaused: false },
      queue: [makeQueued({ id: "q-1", version: 1, text: "Version 1" })],
    });

    // Edit v1 -> v2 via versioned PATCH; HTTP 200 alone does NOT mutate SessionStore.queue
    host.querySelector<HTMLButtonElement>('[data-testid="queue-edit-btn"]')!.click();
    await flushAll();
    const ta = host.querySelector<HTMLTextAreaElement>('[data-testid="queue-edit-textarea"]')!;
    ta.value = "Version 2";
    ta.dispatchEvent(new Event("input", { bubbles: true }));
    await flushAll();
    host.querySelector<HTMLButtonElement>('[data-testid="queue-edit-save"]')!.click();
    await flushAll();

    expect(updateQueuedMessageVersion).toHaveBeenCalledWith(
      "node-local",
      "sess-1",
      "q-1",
      1,
      "Version 2",
    );
    // Still v1 until authoritative WS event arrives
    expect(stores.session.queue[0].version).toBe(1);
    expect(stores.session.queue[0].text).toBe("Version 1");

    // Authoritative WS queue updated event settles the edit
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
          createdAt: "2026-12-06T00:00:02Z",
          payload: {
            kind: "queue",
            action: "updated",
            queuePaused: false,
            message: makeQueued({ id: "q-1", version: 2, text: "Version 2" }),
          },
        },
        // Late lower-version replay must NOT roll back v2 -> v1
        {
          seq: 3,
          sessionId: "sess-1",
          streamId: "stream-root",
          createdAt: "2026-12-06T00:00:03Z",
          payload: {
            kind: "queue",
            action: "enqueued",
            queuePaused: false,
            message: makeQueued({ id: "q-1", version: 1, text: "Version 1" }),
          },
        },
      ],
    });
    await flushAll();
    expect(stores.session.queue[0].version).toBe(2);
    expect(stores.session.queue[0].text).toBe("Version 2");
    expect(host.querySelector('[data-testid="queue-edit-textarea"]')).toBeNull();

    // Versioned DELETE waits for WS deleted event
    host.querySelector<HTMLButtonElement>('[data-testid="queue-delete-btn"]')!.click();
    await flushAll();
    expect(deleteQueuedMessageVersion).toHaveBeenCalledWith("node-local", "sess-1", "q-1", 2);
    expect(stores.session.queue).toHaveLength(1);

    stores.session.handleFrame({
      type: "session.events",
      subId,
      nodeId: "node-local",
      sessionId: "sess-1",
      nodeEpoch: "epoch-1",
      events: [
        {
          seq: 4,
          sessionId: "sess-1",
          streamId: "stream-root",
          createdAt: "2026-12-06T00:00:04Z",
          payload: { kind: "queue", action: "deleted", queuePaused: false, messageId: "q-1" },
        },
      ],
    });
    await flushAll();
    expect(stores.session.queue).toHaveLength(0);

    // Guarded resume works with the active cursor
    await openWithSnapshot(stores, {
      session: { id: "sess-paused", status: "interrupted", queuePaused: true },
      queue: [makeQueued({ id: "q-paused", sessionId: "sess-paused", state: "paused", text: "Readable item" })],
      seq: 7,
    });
    const resumeBtn = host.querySelector<HTMLButtonElement>('[data-testid="queue-resume-btn"]')!;
    expect(resumeBtn.disabled).toBe(false);
    resumeBtn.click();
    await flushAll();
    expect(resumeQueueGuarded).toHaveBeenCalledWith("node-local", "sess-paused", {
      nodeEpoch: "epoch-1",
      seq: 7,
    });
  });

  it("preserves unaccepted edit text on competing PATCH 409 across session switches and allows explicit apply to the actual version", async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, "clipboard", {
      configurable: true,
      value: { writeText },
    });

    const updateQueuedMessageVersion = vi
      .fn<ZavodApi["updateQueuedMessageVersion"]>()
      .mockRejectedValueOnce(new ApiError(409, "conflict", "version mismatch"));
    const stores = createTestStores({ updateQueuedMessageVersion });
    const sendSpy = vi.spyOn(stores.ws, "send").mockReturnValue(true);
    await mountApp(stores);

    await openWithSnapshot(stores, {
      session: { id: "sess-A", status: "running" },
      queue: [makeQueued({ id: "q-race", sessionId: "sess-A", version: 1, text: "Original A" })],
    });

    host.querySelector<HTMLButtonElement>('[data-testid="queue-edit-btn"]')!.click();
    await flushAll();
    const ta = host.querySelector<HTMLTextAreaElement>('[data-testid="queue-edit-textarea"]')!;
    ta.value = "My unsaved edit";
    ta.dispatchEvent(new Event("input", { bubbles: true }));
    await flushAll();
    host.querySelector<HTMLButtonElement>('[data-testid="queue-edit-save"]')!.click();
    await flushAll();

    // Conflict triggers resync and preserves unsaved text separately (no auto-retry)
    expect(updateQueuedMessageVersion).toHaveBeenCalledTimes(1);
    expect(sendSpy).toHaveBeenCalled();

    // Deliver fresh snapshot with competing v2 from another client
    stores.session.handleFrame({
      type: "session.snapshot",
      subId: stores.session.activeSubId!,
      nodeId: "node-local",
      sessionId: "sess-A",
      nodeEpoch: "epoch-1",
      seq: 2,
      state: {
        session: makeSession({ id: "sess-A", status: "running" }),
        streams: [makeRootStream({ sessionId: "sess-A" })],
        events: [],
        queue: [makeQueued({ id: "q-race", sessionId: "sess-A", version: 2, text: "Other client v2" })],
        dialogs: [],
        projects: [],
        sandboxRestartRequired: false,
      },
    });
    await flushAll();

    // Switch to sess-B and back to sess-A -> local edit conflict stays isolated to sess-A
    await openWithSnapshot(stores, { session: { id: "sess-B" }, queue: [] });
    expect(host.querySelector('[data-testid="queue-edit-conflict"]')).toBeNull();

    await openWithSnapshot(stores, {
      session: { id: "sess-A", status: "running" },
      queue: [makeQueued({ id: "q-race", sessionId: "sess-A", version: 2, text: "Other client v2" })],
      seq: 3,
    });

    const conflict = host.querySelector<HTMLElement>('[data-testid="queue-edit-conflict"]')!;
    expect(conflict).not.toBeNull();
    expect(conflict.textContent).toContain("Other client v2");
    expect(
      host.querySelector<HTMLTextAreaElement>('[data-testid="queue-edit-textarea"]')!.value,
    ).toBe("My unsaved edit");

    conflict.querySelector<HTMLButtonElement>('[data-testid="queue-edit-copy-unsaved"]')!.click();
    await flushAll();
    expect(writeText).toHaveBeenCalledWith("My unsaved edit");

    // Explicit apply rebases editor to v2 with the unsaved text
    conflict.querySelector<HTMLButtonElement>('[data-testid="queue-edit-rebase-btn"]')!.click();
    await flushAll();
    expect(host.querySelector('[data-testid="queue-edit-conflict"]')).toBeNull();
    const reopenedTa = host.querySelector<HTMLTextAreaElement>(
      '[data-testid="queue-edit-textarea"]',
    )!;
    expect(reopenedTa.disabled).toBe(false);
    expect(reopenedTa.value).toBe("My unsaved edit");
  });

  it("keeps unsaved edit text visible and copyable when another client deletes the queued item mid-edit, including across session switches", async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, "clipboard", {
      configurable: true,
      value: { writeText },
    });

    const stores = createTestStores();
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    await mountApp(stores);

    const subId = await openWithSnapshot(stores, {
      session: { id: "sess-del-race", status: "running" },
      queue: [makeQueued({ id: "q-del", sessionId: "sess-del-race", version: 1, text: "Original" })],
    });

    host.querySelector<HTMLButtonElement>('[data-testid="queue-edit-btn"]')!.click();
    await flushAll();
    const ta = host.querySelector<HTMLTextAreaElement>('[data-testid="queue-edit-textarea"]')!;
    ta.value = "Important unsaved draft";
    ta.dispatchEvent(new Event("input", { bubbles: true }));
    await flushAll();

    // Another client deletes q-del while user is editing -> queue becomes empty
    stores.session.handleFrame({
      type: "session.events",
      subId,
      nodeId: "node-local",
      sessionId: "sess-del-race",
      nodeEpoch: "epoch-1",
      events: [
        {
          seq: 2,
          sessionId: "sess-del-race",
          streamId: "stream-root",
          createdAt: "2026-12-06T00:00:02Z",
          payload: {
            kind: "queue",
            action: "deleted",
            queuePaused: false,
            messageId: "q-del",
          },
        },
      ],
    });
    await flushAll();

    // Unsaved text remains visible for copying in FeedQueueNotices
    const orphan = host.querySelector<HTMLElement>('[data-testid="queue-orphaned-edit"]')!;
    expect(orphan).not.toBeNull();
    expect(orphan.textContent).toContain("Important unsaved draft");

    // Switch to another session and back -> still visible and copyable
    await openWithSnapshot(stores, { session: { id: "sess-other" }, queue: [] });
    expect(host.querySelector('[data-testid="queue-orphaned-edit"]')).toBeNull();

    await openWithSnapshot(stores, {
      session: { id: "sess-del-race", status: "running" },
      queue: [],
      seq: 3,
    });
    const orphanAfterReturn = host.querySelector<HTMLElement>(
      '[data-testid="queue-orphaned-edit"]',
    )!;
    expect(orphanAfterReturn).not.toBeNull();
    expect(orphanAfterReturn.textContent).toContain("Important unsaved draft");

    orphanAfterReturn
      .querySelector<HTMLButtonElement>('[data-testid="queue-orphaned-copy"]')!
      .click();
    await flushAll();
    expect(writeText).toHaveBeenCalledWith("Important unsaved draft");

    // Explicit dismiss removes it
    orphanAfterReturn
      .querySelector<HTMLButtonElement>('[data-testid="queue-orphaned-dismiss"]')!
      .click();
    await flushAll();
    expect(host.querySelector('[data-testid="queue-orphaned-edit"]')).toBeNull();
  });

  it("promotes queued version atomically via steer, protects against turn-change gestures, and allows explicit same-key replay after 502", async () => {
    const steerSession = vi
      .fn<ZavodApi["steerSession"]>()
      .mockRejectedValueOnce(new ApiError(502, "peer_outcome_uncertain", "Tunnel lost"))
      .mockImplementationOnce(async (_n, _s, commandId) => ({
        commandId,
        mode: "steer",
        accepted: true,
        replayed: true,
        deliveryAttemptId: "att-replayed",
        deliveryState: "delivered",
      }));

    const stores = createTestStores({ steerSession });
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    await mountApp(stores);

    const subId = await openWithSnapshot(stores, {
      session: { id: "sess-promote", status: "running" },
      events: [
        {
          seq: 1,
          sessionId: "sess-promote",
          streamId: "stream-root",
          turnId: "turn-1",
          createdAt: "2026-12-06T00:00:01Z",
          payload: { kind: "turn", status: "started" },
        },
      ],
      queue: [
        makeQueued({
          id: "q-p1",
          sessionId: "sess-promote",
          version: 2,
          text: "Secret promote prompt",
        }),
      ],
    });

    // Gesture protection: turn changes between pointerdown and click -> stale click ignored
    const promoteBtn = host.querySelector<HTMLButtonElement>('[data-testid="queue-promote-btn"]')!;
    dispatchPointerDown(promoteBtn);
    stores.session.handleFrame({
      type: "session.events",
      subId,
      nodeId: "node-local",
      sessionId: "sess-promote",
      nodeEpoch: "epoch-1",
      events: [
        {
          seq: 2,
          sessionId: "sess-promote",
          streamId: "stream-root",
          turnId: "turn-1",
          createdAt: "2026-12-06T00:00:02Z",
          payload: { kind: "turn", status: "completed" },
        },
        {
          seq: 3,
          sessionId: "sess-promote",
          streamId: "stream-root",
          turnId: "turn-2",
          createdAt: "2026-12-06T00:00:03Z",
          payload: { kind: "turn", status: "started" },
        },
      ],
    });
    await flushAll();
    promoteBtn.click();
    await flushAll();
    expect(steerSession).not.toHaveBeenCalled();

    // Fresh click on turn-2 sends atomic steer with expectedTurnId + queuedMessage
    dispatchPointerDown(promoteBtn);
    promoteBtn.click();
    await flushAll();
    expect(steerSession).toHaveBeenCalledTimes(1);
    const [nId, sId, firstKey, firstBody] = steerSession.mock.calls[0];
    expect(nId).toBe("node-local");
    expect(sId).toBe("sess-promote");
    expect(firstBody).toEqual({
      expectedTurnId: "turn-2",
      queuedMessage: { id: "q-p1", version: 2 },
    });

    // Uncertain outcome shows notice and allows explicit same-key replay while turn-2 is still active
    const notice = host.querySelector<HTMLElement>('[data-testid="queue-promote-notice"]')!;
    expect(notice).not.toBeNull();
    expect(notice.dataset.promoteStatus).toBe("uncertain");

    const activeReplayBtn = host.querySelector<HTMLButtonElement>(
      '[data-testid="queue-promote-replay"]',
    )!;
    expect(activeReplayBtn).not.toBeNull();
    expect(activeReplayBtn.disabled).toBe(false);
    activeReplayBtn.click();
    await flushAll();
    expect(steerSession).toHaveBeenCalledTimes(2);
    expect(steerSession.mock.calls[1][2]).toBe(firstKey);
    expect(steerSession.mock.calls[1][3]).toEqual({
      expectedTurnId: "turn-2",
      queuedMessage: { id: "q-p1", version: 2 },
    });
  });

  it("offers safe process restart on live restart-required resume rejection, blocks restart during active turn, clears stale prompt on restart, and ensures Stop menu contrast & aria-describedby + 320px touch targets", async () => {
    const resumeQueueGuarded = vi
      .fn<ZavodApi["resumeQueueGuarded"]>()
      .mockRejectedValueOnce(
        new ApiError(
          409,
          "conflict",
          "conflict: session process requires restart before accepting new input",
          { reason: "restart_required" },
        ),
      );
    const restartSession = vi.fn<ZavodApi["restartSession"]>(async () => ({ ok: true }));
    const stores = createTestStores({ resumeQueueGuarded, restartSession });
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    await mountApp(stores, 320);

    await openWithSnapshot(stores, {
      session: { id: "sess-phone", status: "interrupted", queuePaused: true },
      queue: [
        makeQueued({
          id: "q-long",
          sessionId: "sess-phone",
          state: "paused",
          text: "https://example.test/" + "x".repeat(90),
        }),
      ],
    });

    // 320px touch targets are >= 44x44 and long text wraps
    const editBtn = host.querySelector<HTMLButtonElement>('[data-testid="queue-edit-btn"]')!;
    const resumeBtn = host.querySelector<HTMLButtonElement>('[data-testid="queue-resume-btn"]')!;
    expect(editBtn.className).toContain("min-h-[44px]");
    expect(editBtn.className).toContain("min-w-[44px]");
    expect(resumeBtn.className).toContain("min-h-[44px]");
    expect(
      host.querySelector<HTMLElement>('[data-testid="queue-item-text"]')!.className,
    ).toContain("[overflow-wrap:anywhere]");

    // Live restart-required rejection on resumeQueue does NOT touch sandboxRestartRequired
    resumeBtn.click();
    await flushAll();
    expect(stores.session.sandboxRestartRequired).toBe(false);
    const restartBtn = host.querySelector<HTMLButtonElement>(
      '[data-testid="queue-resume-restart-btn"]',
    )!;
    expect(restartBtn).not.toBeNull();
    expect(restartBtn.disabled).toBe(false);

    // When session transitions to running, restart button is disabled so it never interrupts a new active turn
    stores.session.session = makeSession({
      id: "sess-phone",
      status: "running",
      queuePaused: true,
    });
    await flushAll();
    expect(
      host.querySelector<HTMLButtonElement>('[data-testid="queue-resume-restart-btn"]')!.disabled,
    ).toBe(true);

    // Once session is no longer running, explicit restart succeeds, preserves pause, and clears the stale prompt
    stores.session.session = makeSession({
      id: "sess-phone",
      status: "interrupted",
      queuePaused: true,
    });
    await flushAll();
    const readyRestartBtn = host.querySelector<HTMLButtonElement>(
      '[data-testid="queue-resume-restart-btn"]',
    )!;
    expect(readyRestartBtn.disabled).toBe(false);
    readyRestartBtn.click();
    await flushAll();
    expect(restartSession).toHaveBeenCalledWith("node-local", "sess-phone");
    expect(stores.session.session?.queuePaused).toBe(true);
    expect(host.querySelector('[data-testid="queue-resume-restart-btn"]')).toBeNull();
    expect(host.querySelector('[data-testid="queue-resume-error"]')).toBeNull();

    // Transition back to running for ComposerActionControl Stop menu accessibility check
    stores.session.session = makeSession({
      id: "sess-phone",
      status: "running",
      queuePaused: true,
    });
    await flushAll();

    // ComposerActionControl Stop menu accessibility: high-contrast token + aria-describedby + Shift+F10 keyboard navigation
    const composerTa = host.querySelector<HTMLTextAreaElement>(
      'textarea[aria-label="Message to agent"]',
    )!;
    composerTa.value = "Draft while running";
    composerTa.dispatchEvent(new Event("input", { bubbles: true }));
    await flushAll();
    const sendBtn = host.querySelector<HTMLButtonElement>('[data-testid="composer-send"]')!;
    sendBtn.dispatchEvent(
      new KeyboardEvent("keydown", { key: "F10", shiftKey: true, bubbles: true, cancelable: true }),
    );
    await flushAll();

    const stopItem = document.body.querySelector<HTMLButtonElement>(
      '[data-testid="composer-actions"] [data-action="stop"]',
    )!;
    expect(stopItem).not.toBeNull();
    const descId = stopItem.getAttribute("aria-describedby")!;
    expect(descId).toBeTruthy();
    const descEl = document.getElementById(descId)!;
    expect(descEl).not.toBeNull();
    expect(descEl.className).toContain("text-text-secondary");
    expect(descEl.className).not.toContain("text-text-muted");
    expect(descEl.textContent).toContain("следующий ход");
    expect(descEl.textContent).toContain("очередь на паузу");
    expect(descEl.textContent).toContain("открытые запросы");

    // Close menu with Escape before interacting with feed queue editor
    stopItem.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
    await flushAll();

    // IME composition guard & Escape in queue edit textarea
    editBtn.click();
    await flushAll();
    const qTa = host.querySelector<HTMLTextAreaElement>('[data-testid="queue-edit-textarea"]')!;
    qTa.dispatchEvent(new Event("compositionstart", { bubbles: true }));
    qTa.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
    await flushAll();
    expect(host.querySelector('[data-testid="queue-edit-textarea"]')).not.toBeNull();
    qTa.dispatchEvent(new Event("compositionend", { bubbles: true }));
    qTa.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
    await flushAll();
    expect(host.querySelector('[data-testid="queue-edit-textarea"]')).toBeNull();
  });

  it("never triggers resync on a different active session when a stale queue 409 arrives after switching sessions", async () => {
    let rejectEditA!: (err: unknown) => void;
    const updateQueuedMessageVersion = vi.fn<ZavodApi["updateQueuedMessageVersion"]>(
      () =>
        new Promise((_resolve, reject) => {
          rejectEditA = reject;
        }),
    );
    const stores = createTestStores({ updateQueuedMessageVersion });
    const sendSpy = vi.spyOn(stores.ws, "send").mockReturnValue(true);
    await mountApp(stores);

    await openWithSnapshot(stores, {
      session: { id: "sess-A", status: "running" },
      queue: [makeQueued({ id: "q-a", sessionId: "sess-A", version: 1, text: "Alpha" })],
    });

    host.querySelector<HTMLButtonElement>('[data-testid="queue-edit-btn"]')!.click();
    await flushAll();
    const ta = host.querySelector<HTMLTextAreaElement>('[data-testid="queue-edit-textarea"]')!;
    ta.value = "Alpha edited";
    ta.dispatchEvent(new Event("input", { bubbles: true }));
    await flushAll();
    host.querySelector<HTMLButtonElement>('[data-testid="queue-edit-save"]')!.click();
    await flushAll();

    // Switch to sess-B while sess-A edit HTTP is still in flight
    await openWithSnapshot(stores, {
      session: { id: "sess-B", status: "idle" },
      queue: [],
    });
    const activeSubB = stores.session.activeSubId;
    sendSpy.mockClear();

    // Stale 409 for sess-A arrives while sess-B is active -> must NOT resubscribe sess-B
    rejectEditA(new ApiError(409, "conflict", "Stale conflict on A"));
    await flushAll();

    expect(stores.session.activeSessionId).toBe("sess-B");
    expect(stores.session.activeSubId).toBe(activeSubB);
    expect(sendSpy).not.toHaveBeenCalled();
    expect(stores.queue.getState("node-local", "sess-A").edits["q-a"]).toMatchObject({
      phase: "conflict",
      text: "Alpha edited",
    });
  });

  it("offers restart on normal send 409 restart_required, ignores text-only/legacy 409, preserves draft & pause, and clears only the restarted address", async () => {
    const submitInput = vi
      .fn<ZavodApi["submitInput"]>()
      .mockRejectedValueOnce(
        new ApiError(
          409,
          "conflict",
          "conflict: session process requires restart before accepting new input",
        ),
      )
      .mockRejectedValueOnce(
        new ApiError(
          409,
          "conflict",
          "conflict: session process requires restart before accepting new input",
          { reason: "restart_required" },
        ),
      )
      .mockRejectedValueOnce(
        new ApiError(
          409,
          "conflict",
          "conflict: session process requires restart before accepting new input",
          { reason: "restart_required" },
        ),
      );
    const restartSession = vi.fn<ZavodApi["restartSession"]>(async () => ({ ok: true }));
    const stores = createTestStores({ submitInput, restartSession });
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    await mountApp(stores);

    await openWithSnapshot(stores, {
      session: { id: "sess-A", status: "interrupted", queuePaused: true },
      queue: [makeQueued({ id: "q-a", sessionId: "sess-A", state: "paused", text: "Queued A" })],
    });

    const composerTa = host.querySelector<HTMLTextAreaElement>(
      'textarea[aria-label="Message to agent"]',
    )!;
    composerTa.value = "Draft for A";
    composerTa.dispatchEvent(new Event("input", { bubbles: true }));
    await flushAll();

    // 1. Legacy 409 conflict without details.reason must NOT offer restart
    host.querySelector<HTMLButtonElement>('[data-testid="composer-send"]')!.click();
    await flushAll();
    expect(host.querySelector('[data-testid="session-submission-alert"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="submission-restart-process-btn"]')).toBeNull();
    expect(composerTa.value).toBe("Draft for A");

    // 2. Structured 409 conflict with details.reason === "restart_required" offers restart and preserves draft & pause
    host.querySelector<HTMLButtonElement>('[data-testid="composer-send"]')!.click();
    await flushAll();
    expect(host.querySelector('[data-testid="submission-restart-process-btn"]')).not.toBeNull();
    expect(composerTa.value).toBe("Draft for A");
    expect(stores.session.session?.queuePaused).toBe(true);
    expect(stores.session.sandboxRestartRequired).toBe(false);

    // 3. Another session (sess-B) also receives restart_required
    await openWithSnapshot(stores, {
      session: { id: "sess-B", status: "interrupted", queuePaused: true },
      queue: [],
    });
    composerTa.value = "Draft for B";
    composerTa.dispatchEvent(new Event("input", { bubbles: true }));
    await flushAll();
    host.querySelector<HTMLButtonElement>('[data-testid="composer-send"]')!.click();
    await flushAll();
    expect(host.querySelector('[data-testid="submission-restart-process-btn"]')).not.toBeNull();

    // 4. Restarting sess-B clears ONLY sess-B's stale prompt, keeps draft & pause, and leaves sess-A intact
    host.querySelector<HTMLButtonElement>('[data-testid="submission-restart-process-btn"]')!.click();
    await flushAll();
    expect(restartSession).toHaveBeenCalledWith("node-local", "sess-B");
    expect(host.querySelector('[data-testid="submission-restart-process-btn"]')).toBeNull();
    expect(host.querySelector('[data-testid="session-submission-alert"]')).toBeNull();
    expect(composerTa.value).toBe("Draft for B");
    expect(stores.session.session?.queuePaused).toBe(true);

    // Returning to sess-A shows its restart prompt is still untouched
    await openWithSnapshot(stores, {
      session: { id: "sess-A", status: "interrupted", queuePaused: true },
      queue: [makeQueued({ id: "q-a", sessionId: "sess-A", state: "paused", text: "Queued A" })],
      seq: 2,
    });
    expect(host.querySelector('[data-testid="submission-restart-process-btn"]')).not.toBeNull();
    expect(composerTa.value).toBe("Draft for A");
  });

  it("tracks simultaneous uncertain PATCH and DELETE across two nodes in memory and clears each on authoritative event", async () => {
    const updateQueuedMessageVersion = vi
      .fn<ZavodApi["updateQueuedMessageVersion"]>()
      .mockRejectedValueOnce(new ApiError(502, "peer_outcome_uncertain", "Lost PATCH on node-local"));
    const deleteQueuedMessageVersion = vi
      .fn<ZavodApi["deleteQueuedMessageVersion"]>()
      .mockRejectedValueOnce(new ApiError(502, "peer_outcome_uncertain", "Lost DELETE on node-remote"));

    const stores = createTestStores({ updateQueuedMessageVersion, deleteQueuedMessageVersion });
    addRemoteNode(stores);
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    await mountApp(stores);

    const localItem = makeQueued({ id: "q-dual", sessionId: "sess-dual", version: 1, text: "Local secret text" });
    const remoteItem = makeQueued({ id: "q-dual", sessionId: "sess-dual", version: 1, text: "Remote secret text" });

    // 1. Uncertain PATCH on node-local preserves draft text and disables Save
    await openWithSnapshot(stores, {
      nodeId: "node-local",
      session: { id: "sess-dual", status: "running" },
      queue: [localItem],
    });
    host.querySelector<HTMLButtonElement>('[data-testid="queue-edit-btn"]')!.click();
    await flushAll();
    const ta = host.querySelector<HTMLTextAreaElement>('[data-testid="queue-edit-textarea"]')!;
    ta.value = "Local updated secret";
    ta.dispatchEvent(new Event("input", { bubbles: true }));
    await flushAll();
    host.querySelector<HTMLButtonElement>('[data-testid="queue-edit-save"]')!.click();
    await flushAll();

    expect(host.querySelector<HTMLTextAreaElement>('[data-testid="queue-edit-textarea"]')!.value).toBe("Local updated secret");
    expect(host.querySelector<HTMLButtonElement>('[data-testid="queue-edit-save"]')!.disabled).toBe(true);
    expect(host.querySelector<HTMLElement>('[data-testid="queue-edit-conflict"]')).not.toBeNull();

    // 2. Uncertain DELETE on node-remote for the same sessionId/msgId shows notice and disables Delete
    const subRemote = await openWithSnapshot(stores, {
      nodeId: "node-remote",
      session: { id: "sess-dual", status: "running" },
      queue: [remoteItem],
    });
    host.querySelector<HTMLButtonElement>('[data-testid="queue-delete-btn"]')!.click();
    await flushAll();

    const remoteNotice = host.querySelector<HTMLElement>(
      '[data-testid="queue-delete-notice"][data-queue-id="q-dual"][data-delete-status="uncertain"]',
    )!;
    expect(remoteNotice).not.toBeNull();
    expect(host.querySelector<HTMLButtonElement>('[data-testid="queue-delete-btn"]')!.disabled).toBe(true);
    expect(host.querySelector<HTMLButtonElement>('[data-testid="queue-edit-btn"]')!.disabled).toBe(false);

    // Delayed DELETE removes node-remote q-dual -> clears delete notice
    await deliverQueueEvent(stores, {
      subId: subRemote,
      nodeId: "node-remote",
      sessionId: "sess-dual",
      seq: 2,
      payload: { kind: "queue", action: "deleted", queuePaused: false, messageId: "q-dual" },
    });
    expect(host.querySelector('[data-testid="queue-delete-notice"]')).toBeNull();

    // Return to node-local -> delayed PATCH advancing to v2 reconciles uncertain edit
    const subLocalAgain = await openWithSnapshot(stores, {
      nodeId: "node-local",
      session: { id: "sess-dual", status: "running" },
      queue: [localItem],
      seq: 1,
    });
    await deliverQueueEvent(stores, {
      subId: subLocalAgain,
      nodeId: "node-local",
      sessionId: "sess-dual",
      seq: 2,
      payload: {
        kind: "queue",
        action: "updated",
        queuePaused: false,
        message: makeQueued({ id: "q-dual", sessionId: "sess-dual", version: 2, text: "Delayed PATCH applied" }),
      },
    });
    expect(stores.queue.getState("node-local", "sess-dual").edits["q-dual"]?.phase).not.toBe("uncertain");
  });
});
