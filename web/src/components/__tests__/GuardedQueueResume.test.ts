import { mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import App from "../../App.svelte";
import {
  createApiClient,
  type QueuedMessage,
  type Session,
  type StreamEvent,
} from "../../gen/client.js";
import { ApiError, createZavodApi, type ZavodApi } from "../../lib/api.js";
import { SESSION_COMMAND_RECOVERY_STORAGE_KEY } from "../../lib/sessionCommandRecoveryStorage.js";
import type { AppStores } from "../../stores/app.svelte.js";
import { LayoutStore } from "../../stores/layout.svelte.js";
import {
  installReadingGeometryMock,
  type ReadingGeometryMock,
} from "./readingGeometryMock.js";
import {
  activateSession,
  createMemoryStorage,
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
    text: "Secret queued prompt body",
    state: "paused",
    createdAt: "2026-12-07T00:00:01Z",
    updatedAt: "2026-12-07T00:00:01Z",
    ...overrides,
  };
}

function dispatchPointer(
  target: EventTarget,
  type: "pointerdown" | "pointerup" | "pointercancel",
  opts: { pointerType?: string; pointerId?: number; button?: number } = {},
): void {
  const init = {
    bubbles: true,
    cancelable: true,
    button: opts.button ?? 0,
    clientX: 20,
    clientY: 20,
  };
  const ev =
    typeof PointerEvent === "function"
      ? new PointerEvent(type, {
          ...init,
          pointerType: opts.pointerType ?? "mouse",
          pointerId: opts.pointerId ?? 1,
        })
      : Object.assign(new MouseEvent(type, init), {
          pointerType: opts.pointerType ?? "mouse",
          pointerId: opts.pointerId ?? 1,
        });
  target.dispatchEvent(ev);
}

function makeAssistantTextEvent(
  seq: number,
  sessionId: string,
  text = "Streaming assistant chunk",
): StreamEvent {
  return {
    seq,
    sessionId,
    streamId: "stream-root",
    createdAt: `2026-12-07T00:00:${String(seq).padStart(2, "0")}Z`,
    payload: {
      kind: "message",
      role: "assistant",
      text,
    },
  };
}

function makeQueueResumedEvent(seq: number, sessionId: string): StreamEvent {
  return {
    seq,
    sessionId,
    streamId: "stream-root",
    createdAt: `2026-12-07T00:00:${String(seq).padStart(2, "0")}Z`,
    payload: {
      kind: "queue",
      action: "resumed",
      queuePaused: false,
    },
  };
}

function dispatchPointerClick(
  target: EventTarget,
  opts: { detail?: number; pointerType?: string; button?: number } = {},
): void {
  const ev = new MouseEvent("click", {
    bubbles: true,
    cancelable: true,
    detail: opts.detail ?? 1,
    button: opts.button ?? 0,
  });
  if (opts.pointerType !== undefined) {
    Object.defineProperty(ev, "pointerType", { value: opts.pointerType });
  }
  target.dispatchEvent(ev);
}

function makePausedStopEvent(seq: number, sessionId: string): StreamEvent {
  return {
    seq,
    sessionId,
    streamId: "stream-root",
    createdAt: `2026-12-07T00:00:${String(seq).padStart(2, "0")}Z`,
    payload: {
      kind: "session",
      action: "updated",
      session: makeSession({ id: sessionId, status: "interrupted", queuePaused: true }),
    },
  };
}

async function openWithSnapshot(
  stores: AppStores,
  opts: {
    nodeId?: string;
    session?: Partial<Session>;
    events?: StreamEvent[];
    queue?: QueuedMessage[];
    nodeEpoch?: string;
    seq?: number;
  } = {},
): Promise<string> {
  const nodeId = opts.nodeId ?? "node-local";
  const session = makeSession(opts.session);
  const subId = stores.session.open(nodeId, session.id);
  stores.session.handleFrame({
    type: "session.snapshot",
    subId,
    nodeId,
    sessionId: session.id,
    nodeEpoch: opts.nodeEpoch ?? "epoch-1",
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
  return subId;
}

describe("Guarded queue resume (POST /queue/resume-guarded)", () => {
  let host: HTMLDivElement;
  let mounted: Array<ReturnType<typeof mount>>;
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
    geometry = installReadingGeometryMock();
  });

  afterEach(() => {
    while (mounted.length > 0) unmount(mounted.pop()!);
    host.remove();
    geometry?.restore();
    geometry = null;
    vi.restoreAllMocks();
  });

  it("calls POST /api/nodes/{nodeId}/sessions/{id}/queue/resume-guarded with applied {nodeEpoch, seq} and never calls legacy /queue/resume", async () => {
    const requests: Array<{ method: string; pathname: string; body: unknown }> = [];
    const fetchImpl = vi.fn(async (request: Request): Promise<Response> => {
      requests.push({
        method: request.method,
        pathname: new URL(request.url).pathname,
        body: await request.json(),
      });
      return Response.json({ ok: true });
    });
    const realApi = createZavodApi(
      createApiClient({ baseUrl: "https://hub.example", fetch: fetchImpl }),
    );
    const stores = createTestStores({
      resumeQueueGuarded: realApi.resumeQueueGuarded,
    });
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    await mountApp(stores);

    await openWithSnapshot(stores, {
      session: { id: "sess-guarded", status: "interrupted", queuePaused: true },
      queue: [makeQueued({ id: "q-1", sessionId: "sess-guarded" })],
      nodeEpoch: "epoch-42",
      seq: 7,
    });

    const btn = host.querySelector<HTMLButtonElement>('[data-testid="queue-resume-btn"]')!;
    expect(btn.disabled).toBe(false);
    // Assistive single click without prior pointerdown/keydown sends current cursor
    btn.click();
    await flushAll();

    expect(requests).toEqual([
      {
        method: "POST",
        pathname: "/api/nodes/node-local/sessions/sess-guarded/queue/resume-guarded",
        body: { nodeEpoch: "epoch-42", seq: 7 },
      },
    ]);
  });

  it("keeps original captured cursor across streaming text during touch and long Space, lets owner return 409 on competing Stop, rejects unstarted/cancelled/epoch-changed pointer clicks, recovers on repeat press, and avoids duplicate in-flight requests", async () => {
    let resolveInflight!: (res: { ok: boolean }) => void;
    const resumeQueueGuarded = vi
      .fn<ZavodApi["resumeQueueGuarded"]>()
      .mockResolvedValueOnce({ ok: true })
      .mockResolvedValueOnce({ ok: true })
      .mockRejectedValueOnce(new ApiError(409, "conflict", "stale resume cursor"))
      .mockResolvedValueOnce({ ok: true })
      .mockReturnValueOnce(
        new Promise((resolve) => {
          resolveInflight = resolve;
        }),
      );
    const stores = createTestStores({ resumeQueueGuarded });
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    await mountApp(stores, 390);

    const subId = await openWithSnapshot(stores, {
      session: { id: "sess-race", status: "interrupted", queuePaused: true },
      queue: [makeQueued({ id: "q-race", sessionId: "sess-race" })],
      seq: 5,
    });

    const btn = host.querySelector<HTMLButtonElement>('[data-testid="queue-resume-btn"]')!;

    // 1. Touch pointerdown at seq=5, streaming assistant text advances seq -> 6 before pointerup/click:
    //    passes original captured seq=5 and succeeds.
    dispatchPointer(btn, "pointerdown", { pointerType: "touch", pointerId: 1 });
    stores.session.handleFrame({
      type: "session.events",
      subId,
      nodeId: "node-local",
      sessionId: "sess-race",
      nodeEpoch: "epoch-1",
      events: [makeAssistantTextEvent(6, "sess-race")],
    });
    await flushAll();
    dispatchPointer(btn, "pointerup", { pointerType: "touch", pointerId: 1 });
    dispatchPointerClick(btn, { detail: 1, pointerType: "touch" });
    await flushAll();
    expect(resumeQueueGuarded).toHaveBeenCalledTimes(1);
    expect(resumeQueueGuarded).toHaveBeenLastCalledWith("node-local", "sess-race", {
      nodeEpoch: "epoch-1",
      seq: 5,
    });

    // 2. Long Space at seq=6: key repeat does not overwrite snapshot, streaming text advances seq -> 7,
    //    release click passes original captured seq=6 and succeeds.
    btn.dispatchEvent(
      new KeyboardEvent("keydown", { key: " ", repeat: false, bubbles: true, cancelable: true }),
    );
    btn.dispatchEvent(
      new KeyboardEvent("keydown", { key: " ", repeat: true, bubbles: true, cancelable: true }),
    );
    stores.session.handleFrame({
      type: "session.events",
      subId,
      nodeId: "node-local",
      sessionId: "sess-race",
      nodeEpoch: "epoch-1",
      events: [makeAssistantTextEvent(7, "sess-race", "More streamed text")],
    });
    await flushAll();
    btn.click();
    await flushAll();
    expect(resumeQueueGuarded).toHaveBeenCalledTimes(2);
    expect(resumeQueueGuarded).toHaveBeenLastCalledWith("node-local", "sess-race", {
      nodeEpoch: "epoch-1",
      seq: 6,
    });

    // 3. Competing Stop during touch press (seq=7 -> seq=8): still sends original seq=7 (never substitutes 8),
    //    and owner's 409 conflict explains why it was rejected.
    dispatchPointer(btn, "pointerdown", { pointerType: "touch", pointerId: 2 });
    stores.session.handleFrame({
      type: "session.events",
      subId,
      nodeId: "node-local",
      sessionId: "sess-race",
      nodeEpoch: "epoch-1",
      events: [makePausedStopEvent(8, "sess-race")],
    });
    await flushAll();
    dispatchPointer(btn, "pointerup", { pointerType: "touch", pointerId: 2 });
    dispatchPointerClick(btn, { detail: 1, pointerType: "touch" });
    await flushAll();
    expect(resumeQueueGuarded).toHaveBeenCalledTimes(3);
    expect(resumeQueueGuarded).toHaveBeenLastCalledWith("node-local", "sess-race", {
      nodeEpoch: "epoch-1",
      seq: 7,
    });
    expect(host.querySelector('[data-testid="queue-resume-error"]')?.textContent).toContain(
      "изменилось",
    );

    // 4. pointercancel clears gesture; a stray real pointer click without a new pointerdown
    //    never substitutes a cursor, while a fresh repeat press succeeds with the current cursor.
    await openWithSnapshot(stores, {
      session: { id: "sess-race", status: "interrupted", queuePaused: true },
      queue: [makeQueued({ id: "q-race", sessionId: "sess-race" })],
      seq: 8,
    });
    dispatchPointer(btn, "pointerdown", { pointerType: "touch", pointerId: 3 });
    dispatchPointer(btn, "pointercancel", { pointerType: "touch", pointerId: 3 });
    dispatchPointerClick(btn, { detail: 1, pointerType: "touch" });
    await flushAll();
    expect(resumeQueueGuarded).toHaveBeenCalledTimes(3);

    // Real pointer click with no prior pointerdown is also rejected
    dispatchPointerClick(btn, { detail: 1, pointerType: "mouse" });
    await flushAll();
    expect(resumeQueueGuarded).toHaveBeenCalledTimes(3);

    // A separate control can increase Chromium's tap count. A fresh
    // pointer gesture still uses the current cursor after cancellation.
    dispatchPointer(btn, "pointerdown", { pointerType: "touch", pointerId: 4 });
    dispatchPointer(btn, "pointerup", { pointerType: "touch", pointerId: 4 });
    dispatchPointerClick(btn, { detail: 3, pointerType: "touch" });
    await flushAll();
    expect(resumeQueueGuarded).toHaveBeenCalledTimes(4);
    expect(resumeQueueGuarded).toHaveBeenLastCalledWith("node-local", "sess-race", {
      nodeEpoch: "epoch-1",
      seq: 8,
    });

    // 5. Epoch change between pointerdown and click never substitutes the new epoch
    dispatchPointer(btn, "pointerdown", { pointerType: "mouse", pointerId: 5 });
    const subEpoch2 = await openWithSnapshot(stores, {
      session: { id: "sess-race", status: "interrupted", queuePaused: true },
      queue: [makeQueued({ id: "q-race", sessionId: "sess-race" })],
      nodeEpoch: "epoch-2",
      seq: 2,
    });
    dispatchPointerClick(btn, { detail: 1, pointerType: "mouse" });
    await flushAll();
    expect(resumeQueueGuarded).toHaveBeenCalledTimes(4);

    // 6. Updating status/cursor while a request is in flight never triggers a duplicate request
    dispatchPointer(btn, "pointerdown", { pointerType: "mouse", pointerId: 6 });
    dispatchPointerClick(btn, { detail: 1, pointerType: "mouse" });
    await flushAll();
    expect(resumeQueueGuarded).toHaveBeenCalledTimes(5);
    expect(resumeQueueGuarded).toHaveBeenLastCalledWith("node-local", "sess-race", {
      nodeEpoch: "epoch-2",
      seq: 2,
    });
    expect(btn.disabled).toBe(true);

    stores.session.handleFrame({
      type: "session.events",
      subId: subEpoch2,
      nodeId: "node-local",
      sessionId: "sess-race",
      nodeEpoch: "epoch-2",
      events: [makePausedStopEvent(3, "sess-race")],
    });
    await flushAll();
    expect(resumeQueueGuarded).toHaveBeenCalledTimes(5);

    resolveInflight({ ok: true });
    await flushAll();
    expect(resumeQueueGuarded).toHaveBeenCalledTimes(5);
  });

  it("handles 409 stale-cursor conflict with targeted address resync (never reloading another active session) and allows conscious retry on updated pause", async () => {
    let rejectConflictA!: (err: unknown) => void;
    const resumeQueueGuarded = vi
      .fn<ZavodApi["resumeQueueGuarded"]>()
      .mockImplementationOnce(
        () =>
          new Promise((_resolve, reject) => {
            rejectConflictA = reject;
          }),
      )
      .mockResolvedValueOnce({ ok: true });
    const stores = createTestStores({ resumeQueueGuarded });
    const sendSpy = vi.spyOn(stores.ws, "send").mockReturnValue(true);
    await mountApp(stores);

    await openWithSnapshot(stores, {
      session: { id: "sess-A", status: "interrupted", queuePaused: true },
      queue: [makeQueued({ id: "q-a", sessionId: "sess-A" })],
      seq: 10,
    });

    host.querySelector<HTMLButtonElement>('[data-testid="queue-resume-btn"]')!.click();
    await flushAll();
    expect(resumeQueueGuarded).toHaveBeenCalledWith("node-local", "sess-A", {
      nodeEpoch: "epoch-1",
      seq: 10,
    });

    // Switch to sess-B before sess-A's 409 settles -> must NOT resubscribe sess-B
    await openWithSnapshot(stores, {
      session: { id: "sess-B", status: "idle", queuePaused: false },
      queue: [],
      seq: 20,
    });
    const subB = stores.session.activeSubId;
    sendSpy.mockClear();

    rejectConflictA(new ApiError(409, "conflict", "stale resume cursor"));
    await flushAll();
    expect(stores.session.activeSessionId).toBe("sess-B");
    expect(stores.session.activeSubId).toBe(subB);
    expect(sendSpy).not.toHaveBeenCalled();

    // Return to sess-A with updated snapshot (seq=11, still paused) -> alert visible and button enabled for conscious press
    await openWithSnapshot(stores, {
      session: { id: "sess-A", status: "interrupted", queuePaused: true },
      queue: [makeQueued({ id: "q-a", sessionId: "sess-A" })],
      seq: 11,
    });
    const alert = host.querySelector<HTMLElement>('[data-testid="queue-resume-error"]')!;
    expect(alert).not.toBeNull();
    expect(alert.dataset.restartRequired).toBe("false");
    expect(alert.dataset.resumeUncertain).toBe("false");
    expect(alert.textContent).toContain("изменилось");

    const retryBtn = host.querySelector<HTMLButtonElement>('[data-testid="queue-resume-btn"]')!;
    expect(retryBtn.disabled).toBe(false);
    retryBtn.click();
    await flushAll();
    expect(resumeQueueGuarded).toHaveBeenCalledTimes(2);
    expect(resumeQueueGuarded).toHaveBeenLastCalledWith("node-local", "sess-A", {
      nodeEpoch: "epoch-1",
      seq: 11,
    });
    expect(host.querySelector('[data-testid="queue-resume-error"]')).toBeNull();
  });

  it("disables resume on missing cursor and on old nodes without supportsGuardedResume while keeping queue, edit, delete, and Stop independent", async () => {
    const resumeQueueGuarded = vi.fn<ZavodApi["resumeQueueGuarded"]>(async () => ({ ok: true }));
    const stopSession = vi.fn<ZavodApi["stopSession"]>(async () => ({ ok: true }));
    const stores = createTestStores({ resumeQueueGuarded, stopSession });
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    await mountApp(stores, 390);

    // 1. Missing cursor (session present without applied snapshot cursor) -> disabled
    activateSession(stores, [], { id: "sess-no-cursor", status: "interrupted", queuePaused: true });
    stores.session.queue = [makeQueued({ id: "q-nc", sessionId: "sess-no-cursor" })];
    await flushAll();
    const noCursorBtn = host.querySelector<HTMLButtonElement>('[data-testid="queue-resume-btn"]')!;
    expect(noCursorBtn.disabled).toBe(true);
    noCursorBtn.click();
    await flushAll();
    expect(resumeQueueGuarded).not.toHaveBeenCalled();

    // 2. Real node without supportsGuardedResume (while supportsGuardedDelivery remains true)
    stores.shell.nodes["node-local"] = {
      ...stores.shell.nodes["node-local"],
      supportsGuardedDelivery: true,
      supportsGuardedResume: false,
    };
    await openWithSnapshot(stores, {
      session: { id: "sess-old-resume", status: "running", queuePaused: true },
      queue: [makeQueued({ id: "q-or", sessionId: "sess-old-resume" })],
      seq: 4,
    });

    const oldBtn = host.querySelector<HTMLButtonElement>('[data-testid="queue-resume-btn"]')!;
    expect(oldBtn.disabled).toBe(true);
    expect(oldBtn.className).toContain("min-h-[44px]");
    const oldNotice = host.querySelector<HTMLElement>('[data-testid="queue-resume-old-node-notice"]')!;
    expect(oldNotice).not.toBeNull();
    expect(oldNotice.textContent).toContain("Обновите узел");

    // Keyboard, mouse, and touch attempts on disabled button never send any request
    dispatchPointer(oldBtn, "pointerdown", { pointerType: "touch", pointerId: 1 });
    oldBtn.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
    oldBtn.click();
    await flushAll();
    expect(resumeQueueGuarded).not.toHaveBeenCalled();

    // Guarded delivery (edit/delete) and Stop remain independently available
    expect(host.querySelector('[data-testid="queue-edit-btn"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="queue-delete-btn"]')).not.toBeNull();
    const stopBtn = host.querySelector<HTMLButtonElement>('[data-testid="composer-send"]')!;
    expect(stopBtn.dataset.action).toBe("stop");
    expect(stopBtn.disabled).toBe(false);
    stopBtn.click();
    await flushAll();
    expect(stopSession).toHaveBeenCalledWith("node-local", "sess-old-resume");
  });

  it("recovers guarded resume uncertainty across reload without storing queue text, clears on superseded pause for new explicit success, and never transfers gesture across sessions", async () => {
    const storage = createMemoryStorage();
    const resumeQueueGuarded = vi
      .fn<ZavodApi["resumeQueueGuarded"]>()
      .mockRejectedValueOnce(new ApiError(502, "peer_outcome_uncertain", "Tunnel lost"))
      .mockResolvedValueOnce({ ok: true });

    const stores1 = createTestStores({ resumeQueueGuarded }, undefined, storage);
    vi.spyOn(stores1.ws, "send").mockReturnValue(true);
    await mountApp(stores1);

    await openWithSnapshot(stores1, {
      session: { id: "sess-rec", status: "interrupted", queuePaused: true },
      queue: [makeQueued({ id: "q-rec", sessionId: "sess-rec", text: "TOP-SECRET-QUEUE-TEXT" })],
      seq: 3,
    });

    host.querySelector<HTMLButtonElement>('[data-testid="queue-resume-btn"]')!.click();
    await flushAll();
    const storedRaw = storage.data.get(SESSION_COMMAND_RECOVERY_STORAGE_KEY)!;
    expect(storedRaw).toContain("queue_resume");
    expect(storedRaw).not.toContain("TOP-SECRET-QUEUE-TEXT");

    // Simulate reload
    unmount(mounted.pop()!);
    const stores2 = createTestStores({ resumeQueueGuarded }, undefined, storage);
    vi.spyOn(stores2.ws, "send").mockReturnValue(true);
    await mountApp(stores2);

    const subId = await openWithSnapshot(stores2, {
      session: { id: "sess-rec", status: "interrupted", queuePaused: true },
      queue: [makeQueued({ id: "q-rec", sessionId: "sess-rec", text: "TOP-SECRET-QUEUE-TEXT" })],
      seq: 3,
    });

    const recoveredAlert = host.querySelector<HTMLElement>('[data-testid="queue-resume-error"]')!;
    expect(recoveredAlert).not.toBeNull();
    expect(recoveredAlert.dataset.resumeUncertain).toBe("true");
    expect(recoveredAlert.textContent).not.toContain("даже после новой паузы");
    expect(
      host.querySelector<HTMLButtonElement>('[data-testid="queue-resume-btn"]')!.disabled,
    ).toBe(true);

    // Newer Stop arrives (seq=4) -> old guarded uncertainty clears and new explicit resume succeeds
    stores2.session.handleFrame({
      type: "session.events",
      subId,
      nodeId: "node-local",
      sessionId: "sess-rec",
      nodeEpoch: "epoch-1",
      events: [makePausedStopEvent(4, "sess-rec")],
    });
    await flushAll();
    expect(host.querySelector('[data-testid="queue-resume-error"]')).toBeNull();
    const readyBtn = host.querySelector<HTMLButtonElement>('[data-testid="queue-resume-btn"]')!;
    expect(readyBtn.disabled).toBe(false);
    readyBtn.click();
    await flushAll();
    expect(resumeQueueGuarded).toHaveBeenCalledTimes(2);
    expect(resumeQueueGuarded).toHaveBeenLastCalledWith("node-local", "sess-rec", {
      nodeEpoch: "epoch-1",
      seq: 4,
    });

    // Switching to another paused session after pointerdown on sess-rec never transfers the gesture
    const recBtn = host.querySelector<HTMLButtonElement>('[data-testid="queue-resume-btn"]')!;
    dispatchPointer(recBtn, "pointerdown", { pointerType: "mouse", pointerId: 9 });
    await openWithSnapshot(stores2, {
      session: { id: "sess-other", status: "interrupted", queuePaused: true },
      queue: [makeQueued({ id: "q-other", sessionId: "sess-other" })],
      seq: 12,
    });
    recBtn.click();
    await flushAll();
    expect(resumeQueueGuarded).toHaveBeenCalledTimes(2);
  });

  it("reconciles late HTTP drop against already-applied WS unpause and new pause without auto-resuming or blocking conscious retry, while keeping uncertainty when only text arrived", async () => {
    let rejectFirstDrop!: (err: unknown) => void;
    let rejectSecondDrop!: (err: unknown) => void;
    const storage = createMemoryStorage();
    const resumeQueueGuarded = vi
      .fn<ZavodApi["resumeQueueGuarded"]>()
      .mockImplementationOnce(
        () =>
          new Promise((_resolve, reject) => {
            rejectFirstDrop = reject;
          }),
      )
      .mockResolvedValueOnce({ ok: true })
      .mockImplementationOnce(
        () =>
          new Promise((_resolve, reject) => {
            rejectSecondDrop = reject;
          }),
      );
    const stores = createTestStores({ resumeQueueGuarded }, undefined, storage);
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    await mountApp(stores);

    const subId = await openWithSnapshot(stores, {
      session: { id: "sess-late-drop", status: "interrupted", queuePaused: true },
      queue: [makeQueued({ id: "q-1", sessionId: "sess-late-drop", text: "First paused item" })],
      seq: 5,
    });

    // 1. User clicks Resume at seq=5 -> request is in flight
    const btn = host.querySelector<HTMLButtonElement>('[data-testid="queue-resume-btn"]')!;
    btn.click();
    await flushAll();
    expect(resumeQueueGuarded).toHaveBeenCalledTimes(1);
    expect(resumeQueueGuarded).toHaveBeenLastCalledWith("node-local", "sess-late-drop", {
      nodeEpoch: "epoch-1",
      seq: 5,
    });
    expect(stores.queue.getState("node-local", "sess-late-drop").resume.busy).toBe(true);

    // 2. While HTTP is still in flight, WS delivers resume -> work -> new pause at seq=8
    stores.session.handleFrame({
      type: "session.events",
      subId,
      nodeId: "node-local",
      sessionId: "sess-late-drop",
      nodeEpoch: "epoch-1",
      events: [
        makeQueueResumedEvent(6, "sess-late-drop"),
        makeAssistantTextEvent(7, "sess-late-drop", "Work after resume"),
        makePausedStopEvent(8, "sess-late-drop"),
      ],
    });
    await flushAll();
    // Still in-flight: must NOT prematurely resolve busy from WS alone
    expect(stores.queue.getState("node-local", "sess-late-drop").resume.busy).toBe(true);

    // 3. First HTTP response drops (502): re-reconciling against already-applied seq=6..8
    //    clears stale uncertainty without auto-resuming the new pause
    rejectFirstDrop(new ApiError(502, "peer_outcome_uncertain", "HTTP response lost"));
    await flushAll();

    expect(stores.queue.getState("node-local", "sess-late-drop").resume.busy).toBe(false);
    expect(stores.queue.getState("node-local", "sess-late-drop").resume.uncertain).toBe(false);
    expect(storage.data.has(SESSION_COMMAND_RECOVERY_STORAGE_KEY)).toBe(false);
    expect(host.querySelector('[data-testid="queue-resume-error"]')).toBeNull();
    expect(resumeQueueGuarded).toHaveBeenCalledTimes(1);

    const readyBtn = host.querySelector<HTMLButtonElement>('[data-testid="queue-resume-btn"]')!;
    expect(readyBtn.disabled).toBe(false);

    // 4. Conscious retry sends the new cursor seq=8 and succeeds
    readyBtn.click();
    await flushAll();
    expect(resumeQueueGuarded).toHaveBeenCalledTimes(2);
    expect(resumeQueueGuarded).toHaveBeenLastCalledWith("node-local", "sess-late-drop", {
      nodeEpoch: "epoch-1",
      seq: 8,
    });

    // 5. Contrast: if only assistant text arrives (no session/queue event) before HTTP drops,
    //    the delayed guarded command can still clear the same pause -> uncertainty MUST remain active.
    readyBtn.click();
    await flushAll();
    expect(resumeQueueGuarded).toHaveBeenCalledTimes(3);
    stores.session.handleFrame({
      type: "session.events",
      subId,
      nodeId: "node-local",
      sessionId: "sess-late-drop",
      nodeEpoch: "epoch-1",
      events: [makeAssistantTextEvent(9, "sess-late-drop", "Harmless text while paused")],
    });
    await flushAll();
    rejectSecondDrop(new ApiError(502, "peer_outcome_uncertain", "HTTP response lost"));
    await flushAll();

    expect(stores.queue.getState("node-local", "sess-late-drop").resume.uncertain).toBe(true);
    expect(storage.data.has(SESSION_COMMAND_RECOVERY_STORAGE_KEY)).toBe(true);
    expect(
      host.querySelector<HTMLButtonElement>('[data-testid="queue-resume-btn"]')!.disabled,
    ).toBe(true);
  });
});
