import { mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import App from "../../App.svelte";
import type { StreamEvent } from "../../gen/client.js";
import { ApiError, type ZavodApi } from "../../lib/api.js";
import { LayoutStore } from "../../stores/layout.svelte.js";
import {
  createTestStores,
  flushAll,
  makeRootStream,
  makeSession,
} from "./shellFixtures.js";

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

function makeTurnEvent(
  seq: number,
  turnId: string,
  status: "started" | "completed" | "interrupted",
  sessionId = "sess-1",
): StreamEvent {
  return {
    seq,
    sessionId,
    streamId: "stream-root",
    turnId,
    createdAt: `2026-12-06T00:00:${String(seq).padStart(2, "0")}Z`,
    payload: { kind: "turn", status },
  };
}

function makeSessionUpdateEvent(
  seq: number,
  status: "running" | "idle" | "stopping" | "interrupted",
  queuePaused: boolean,
  sessionId = "sess-1",
): StreamEvent {
  return {
    seq,
    sessionId,
    streamId: "stream-root",
    createdAt: `2026-12-06T00:00:${String(seq).padStart(2, "0")}Z`,
    payload: {
      kind: "session",
      action: "updated",
      session: makeSession({ id: sessionId, status, queuePaused }),
    },
  };
}

describe("Session-wide Stop semantics, turn-change races, late HTTP ordering, and explicit reconciliation", () => {
  let host: HTMLDivElement;
  let origMatchMedia: typeof window.matchMedia | undefined;

  beforeEach(() => {
    host = document.createElement("div");
    document.body.appendChild(host);
    window.history.replaceState(null, "", "/");
    origMatchMedia = window.matchMedia;
    setDesktopPointer();
  });

  afterEach(() => {
    host.remove();
    if (origMatchMedia === undefined) {
      delete (window as { matchMedia?: typeof window.matchMedia }).matchMedia;
    } else {
      window.matchMedia = origMatchMedia;
    }
    vi.restoreAllMocks();
  });

  it("keeps in-flight Stop warning across turn-1 idle and turn-2 start, waits for HTTP before transitioning from requesting, blocks duplicate Stop, and preserves Continue + queuePaused", async () => {
    let resolveStop!: (val: { ok: boolean }) => void;
    const stopSession = vi.fn<ZavodApi["stopSession"]>(
      () =>
        new Promise((resolve) => {
          resolveStop = resolve;
        }),
    );
    const submitInput = vi.fn<ZavodApi["submitInput"]>(
      async (_n, _s, commandId, body) => ({
        commandId,
        mode: body.mode,
        accepted: true,
        replayed: false,
        deliveryState: "delivered",
      }),
    );
    const resumeQueueGuarded = vi.fn<ZavodApi["resumeQueueGuarded"]>();
    const stores = createTestStores({ stopSession, submitInput, resumeQueueGuarded });
    vi.spyOn(stores.ws, "send").mockReturnValue(true);

    let now = 50_000;
    const nowSpy = vi.spyOn(Date, "now").mockImplementation(() => now);

    const subId = stores.session.open("node-local", "sess-1");
    stores.session.handleFrame({
      type: "session.snapshot",
      subId,
      nodeId: "node-local",
      sessionId: "sess-1",
      nodeEpoch: "epoch-1",
      seq: 1,
      state: {
        session: makeSession({ id: "sess-1", status: "running", queuePaused: false }),
        streams: [makeRootStream({ sessionId: "sess-1" })],
        events: [makeTurnEvent(1, "turn-1", "started")],
        queue: [],
        dialogs: [],
        projects: [],
        sandboxRestartRequired: false,
      },
    });

    const component = mount(App, {
      target: host,
      props: {
        stores,
        layout: new LayoutStore({ viewportWidth: 1365, storage: null }),
        autoStart: false,
      },
    });

    try {
      await flushAll();
      const primaryBtn = () =>
        host.querySelector<HTMLButtonElement>('[data-testid="composer-send"]')!;
      const stopStatusBanner = () =>
        host.querySelector<HTMLElement>('[data-testid="session-stop-status"]');

      // Explicit session-process label and accessible hint without colons
      expect(primaryBtn().getAttribute("aria-label")).toBe("Остановить процесс сессии");
      const tipId = primaryBtn().getAttribute("aria-describedby")!;
      const tipText = document.getElementById(tipId)?.textContent ?? "";
      expect(tipText).toContain("на момент получения команды");
      expect(tipText).toContain("следующий ход");
      expect(tipText).toContain("очередь на паузу");
      expect(tipText).toContain("открытые запросы");

      // Send Stop -> requesting banner explains session-wide effect without colons
      primaryBtn().click();
      await flushAll();
      expect(stopSession).toHaveBeenCalledTimes(1);
      expect(stores.session.stopPhase).toBe("requesting");
      expect(stopStatusBanner()?.dataset.stopPhase).toBe("requesting");
      expect(stopStatusBanner()?.textContent).toContain("на момент получения команды");
      expect(stopStatusBanner()?.textContent).not.toContain(":");

      // Turn 1 finishes on its own (idle) BEFORE Stop arrives -> must NOT declare Stop completed
      stores.session.handleFrame({
        type: "session.events",
        subId,
        nodeId: "node-local",
        sessionId: "sess-1",
        nodeEpoch: "epoch-1",
        events: [
          makeTurnEvent(2, "turn-1", "completed"),
          makeSessionUpdateEvent(3, "idle", false),
        ],
      });
      await flushAll();
      expect(stores.session.stopPhase).toBe("requesting");
      expect(stores.session.confirmedStop).toBe(false);
      expect(stopStatusBanner()?.dataset.stopPhase).toBe("requesting");
      expect(primaryBtn().dataset.action).toBe("send");

      // Turn 2 starts (running) BEFORE Stop arrives -> warning stays visible, duplicate Stop stays blocked
      stores.session.handleFrame({
        type: "session.events",
        subId,
        nodeId: "node-local",
        sessionId: "sess-1",
        nodeEpoch: "epoch-1",
        events: [
          makeTurnEvent(4, "turn-2", "started"),
          makeSessionUpdateEvent(5, "running", false),
        ],
      });
      await flushAll();
      expect(stores.session.stopPhase).toBe("requesting");
      expect(stopStatusBanner()?.dataset.stopPhase).toBe("requesting");
      expect(primaryBtn().dataset.action).toBe("stop");
      expect(primaryBtn().disabled).toBe(true);

      now += 500;
      primaryBtn().click();
      await stores.session.stop();
      await flushAll();
      expect(stopSession).toHaveBeenCalledTimes(1);

      // WS delivers stopping(queuePaused: true) BEFORE HTTP settles -> stays requesting until HTTP confirms
      stores.session.handleFrame({
        type: "session.events",
        subId,
        nodeId: "node-local",
        sessionId: "sess-1",
        nodeEpoch: "epoch-1",
        events: [makeSessionUpdateEvent(6, "stopping", true)],
      });
      await flushAll();
      expect(stores.session.session?.status).toBe("stopping");
      expect(stores.session.stopPhase).toBe("requesting");
      expect(stopStatusBanner()?.dataset.stopPhase).toBe("requesting");
      expect(stopStatusBanner()?.textContent).not.toContain(":");
      expect(primaryBtn().disabled).toBe(true);

      // Direct HTTP 200 confirms our Stop while session is stopping -> requested
      resolveStop({ ok: true });
      await flushAll();
      expect(stores.session.stopPhase).toBe("requested");
      expect(stopStatusBanner()?.dataset.stopPhase).toBe("requested");
      expect(stores.session.stopError).toBeNull();
      expect(host.querySelector('[data-testid="session-stop-error"]')).toBeNull();

      // Duplicate Stop remains blocked while stopPhase === "requested"
      await stores.session.stop();
      expect(stopSession).toHaveBeenCalledTimes(1);

      // WS confirms interrupted(queuePaused: true) -> completed, Continue enabled, queuePaused preserved
      stores.session.handleFrame({
        type: "session.events",
        subId,
        nodeId: "node-local",
        sessionId: "sess-1",
        nodeEpoch: "epoch-1",
        events: [
          makeTurnEvent(7, "turn-2", "interrupted"),
          makeSessionUpdateEvent(8, "interrupted", true),
        ],
      });
      await flushAll();
      expect(stores.session.stopPhase).toBe("completed");
      expect(stores.session.confirmedStop).toBe(true);
      expect(stores.session.session?.queuePaused).toBe(true);
      expect(host.querySelector('[data-testid="session-stop-status"]')).toBeNull();
      const completedHint = host.querySelector<HTMLElement>(
        '[data-testid="session-continue-hint"]',
      );
      expect(host.querySelectorAll('[data-testid="session-continue-hint"]').length).toBe(1);
      expect(completedHint?.dataset.stopPhase).toBe("completed");
      expect(completedHint?.textContent).toContain("Процесс сессии остановлен");
      expect(completedHint?.textContent).toContain("Продолжай");
      expect(completedHint?.textContent).toContain("паузу очереди");
      expect(primaryBtn().dataset.action).toBe("continue");
      expect(primaryBtn().disabled).toBe(false);

      now += 500;
      primaryBtn().click();
      await flushAll();
      expect(submitInput).toHaveBeenCalledTimes(1);
      expect(submitInput.mock.calls[0][3]).toEqual({
        mode: "send",
        text: "Продолжай",
      });
      expect(resumeQueueGuarded).not.toHaveBeenCalled();
      expect(stores.session.session?.queuePaused).toBe(true);
    } finally {
      nowSpy.mockRestore();
      unmount(component);
    }
  });

  it("keeps uncertain Stop warning across turn change without auto-retry and resolves only on explicit reconcile", async () => {
    const stopSession = vi
      .fn<ZavodApi["stopSession"]>()
      .mockRejectedValueOnce(
        new ApiError(502, "peer_outcome_uncertain", "Connection lost"),
      );
    const stores = createTestStores({ stopSession });
    const sendSpy = vi.spyOn(stores.ws, "send").mockReturnValue(true);

    const subId = stores.session.open("node-local", "sess-1");
    stores.session.handleFrame({
      type: "session.snapshot",
      subId,
      nodeId: "node-local",
      sessionId: "sess-1",
      nodeEpoch: "epoch-1",
      seq: 1,
      state: {
        session: makeSession({ id: "sess-1", status: "running", queuePaused: false }),
        streams: [makeRootStream({ sessionId: "sess-1" })],
        events: [makeTurnEvent(1, "turn-1", "started")],
        queue: [],
        dialogs: [],
        projects: [],
        sandboxRestartRequired: false,
      },
    });

    const component = mount(App, {
      target: host,
      props: {
        stores,
        layout: new LayoutStore({ viewportWidth: 1365, storage: null }),
        autoStart: false,
      },
    });

    try {
      await flushAll();
      const primaryBtn = () =>
        host.querySelector<HTMLButtonElement>('[data-testid="composer-send"]')!;
      const stopErrorAlert = () =>
        host.querySelector<HTMLElement>('[data-testid="session-stop-error"]');

      primaryBtn().click();
      await flushAll();
      expect(stopSession).toHaveBeenCalledTimes(1);
      expect(stores.session.stopPhase).toBe("uncertain");
      expect(stopErrorAlert()?.dataset.stopPhase).toBe("uncertain");
      expect(stopErrorAlert()?.textContent).not.toContain(":");
      expect(primaryBtn().disabled).toBe(true);

      // Another client's stopping + interrupted + turn-2 start MUST NOT dismiss uncertain warning
      stores.session.handleFrame({
        type: "session.events",
        subId,
        nodeId: "node-local",
        sessionId: "sess-1",
        nodeEpoch: "epoch-1",
        events: [
          makeSessionUpdateEvent(2, "stopping", true),
          makeTurnEvent(3, "turn-1", "interrupted"),
          makeSessionUpdateEvent(4, "interrupted", true),
        ],
      });
      await flushAll();
      expect(stores.session.session?.status).toBe("interrupted");
      expect(stores.session.confirmedStop).toBe(true);
      expect(stores.session.stopPhase).toBe("uncertain");
      expect(stopErrorAlert()?.dataset.stopPhase).toBe("uncertain");
      expect(stopErrorAlert()?.textContent).toContain("задержавшаяся команда");
      const alertsScroll = host.querySelector<HTMLElement>(
        '[data-testid="composer-alerts-scroll"]',
      )!;
      const continueHint = host.querySelector<HTMLElement>(
        '[data-testid="session-continue-hint"]',
      )!;
      const fieldBox = host.querySelector<HTMLElement>(
        '[data-testid="composer-field-box"]',
      )!;
      expect(continueHint).not.toBeNull();
      expect(continueHint.dataset.stopPhase).toBe("continue-hint");
      expect(continueHint.textContent).toContain("Продолжай");
      expect(continueHint.textContent).toContain("паузу очереди");
      expect(continueHint.textContent).not.toContain("Процесс сессии остановлен");
      expect(alertsScroll.contains(continueHint)).toBe(false);
      expect(
        alertsScroll.compareDocumentPosition(continueHint) &
          Node.DOCUMENT_POSITION_FOLLOWING,
      ).toBeTruthy();
      expect(
        continueHint.compareDocumentPosition(fieldBox) &
          Node.DOCUMENT_POSITION_FOLLOWING,
      ).toBeTruthy();
      expect(stopSession).toHaveBeenCalledTimes(1);

      // Typing draft switches primary action away from Continue -> hint does not promise "Продолжай"
      const textarea = host.querySelector<HTMLTextAreaElement>(
        'textarea[aria-label="Message to agent"]',
      )!;
      textarea.value = "Draft hides continue promise";
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      expect(host.querySelector('[data-testid="session-continue-hint"]')).toBeNull();
      textarea.value = "";
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      expect(host.querySelector('[data-testid="session-continue-hint"]')).not.toBeNull();

      // Turn-2 starts after client B's stop -> uncertain warning stays visible and blocks duplicate Stop
      stores.session.handleFrame({
        type: "session.events",
        subId,
        nodeId: "node-local",
        sessionId: "sess-1",
        nodeEpoch: "epoch-1",
        events: [
          makeTurnEvent(5, "turn-2", "started"),
          makeSessionUpdateEvent(6, "running", false),
        ],
      });
      await flushAll();
      expect(stores.session.stopPhase).toBe("uncertain");
      expect(stopErrorAlert()?.dataset.stopPhase).toBe("uncertain");
      expect(host.querySelector('[data-testid="session-stop-status"]')).toBeNull();
      expect(host.querySelector('[data-testid="session-continue-hint"]')).toBeNull();
      expect(primaryBtn().disabled).toBe(true);
      await stores.session.stop();
      expect(stopSession).toHaveBeenCalledTimes(1);

      // Explicit reconcile requests fresh snapshot without auto-retrying POST /stop
      sendSpy.mockClear();
      host
        .querySelector<HTMLButtonElement>('[data-testid="stop-reconcile-btn"]')!
        .click();
      await flushAll();
      expect(sendSpy).toHaveBeenCalled();
      expect(stopSession).toHaveBeenCalledTimes(1);

      // Fresh snapshot shows turn-2 still running -> keeps residual-risk uncertain warning honestly
      // until delayed Stop arrives or user explicitly dismisses the check
      stores.session.handleFrame({
        type: "session.snapshot",
        subId: stores.session.activeSubId!,
        nodeId: "node-local",
        sessionId: "sess-1",
        nodeEpoch: "epoch-1",
        seq: 6,
        state: {
          session: makeSession({ id: "sess-1", status: "running", queuePaused: false }),
          streams: [makeRootStream({ sessionId: "sess-1" })],
          events: [
            makeTurnEvent(1, "turn-1", "started"),
            makeTurnEvent(3, "turn-1", "interrupted"),
            makeTurnEvent(5, "turn-2", "started"),
          ],
          queue: [],
          dialogs: [],
          projects: [],
          sandboxRestartRequired: false,
        },
      });
      await flushAll();
      expect(stores.session.stopPhase).toBe("uncertain");
      expect(stopErrorAlert()?.textContent).toContain("выполняет ход");
      expect(stopErrorAlert()?.textContent).not.toContain(":");
      expect(primaryBtn().disabled).toBe(true);

      // Explicit dismissal clears the residual-risk check and re-enables Stop
      host
        .querySelector<HTMLButtonElement>('[data-testid="stop-dismiss-btn"]')!
        .click();
      await flushAll();
      expect(stores.session.stopPhase).toBe("idle");
      expect(stores.session.stopError).toBeNull();
      expect(stopErrorAlert()).toBeNull();
      expect(primaryBtn().disabled).toBe(false);
    } finally {
      unmount(component);
    }
  });

  it("does not report confirmed Stop when turn-1 ends on its own before delayed HTTP 200 arrives", async () => {
    let resolveStop!: (val: { ok: boolean }) => void;
    const stopSession = vi.fn<ZavodApi["stopSession"]>(
      () =>
        new Promise((resolve) => {
          resolveStop = resolve;
        }),
    );
    const stores = createTestStores({ stopSession });
    vi.spyOn(stores.ws, "send").mockReturnValue(true);

    const subId = stores.session.open("node-local", "sess-1");
    stores.session.handleFrame({
      type: "session.snapshot",
      subId,
      nodeId: "node-local",
      sessionId: "sess-1",
      nodeEpoch: "epoch-1",
      seq: 1,
      state: {
        session: makeSession({ id: "sess-1", status: "running", queuePaused: false }),
        streams: [makeRootStream({ sessionId: "sess-1" })],
        events: [makeTurnEvent(1, "turn-1", "started")],
        queue: [],
        dialogs: [],
        projects: [],
        sandboxRestartRequired: false,
      },
    });

    const stopPromise = stores.session.stop();
    expect(stores.session.stopPhase).toBe("requesting");

    // Turn 1 finishes on its own while Stop HTTP is still in flight
    stores.session.handleFrame({
      type: "session.events",
      subId,
      nodeId: "node-local",
      sessionId: "sess-1",
      nodeEpoch: "epoch-1",
      events: [
        makeTurnEvent(2, "turn-1", "completed"),
        makeSessionUpdateEvent(3, "idle", false),
      ],
    });
    expect(stores.session.stopPhase).toBe("requesting");

    // Delayed HTTP 200 arrives while session is idle -> clears to idle without false completed/Continue
    resolveStop({ ok: true });
    await stopPromise;
    expect(stores.session.stopPhase).toBe("idle");
    expect(stores.session.confirmedStop).toBe(false);
  });

  it("syncs Continue hint with actual primary button availability when an incomplete upload blocks Continue and formats hint without concatenation or duplicate pause", async () => {
    let rejectUpload!: (err: unknown) => void;
    const putSessionUpload = vi.fn<ZavodApi["putSessionUpload"]>(
      () =>
        new Promise((_resolve, reject) => {
          rejectUpload = reject;
        }),
    );
    const stopSession = vi.fn<ZavodApi["stopSession"]>(async () => ({ ok: true }));
    const stores = createTestStores({ stopSession, putSessionUpload });
    vi.spyOn(stores.ws, "send").mockReturnValue(true);

    const subId = stores.session.open("node-local", "sess-1");
    stores.session.handleFrame({
      type: "session.snapshot",
      subId,
      nodeId: "node-local",
      sessionId: "sess-1",
      nodeEpoch: "epoch-1",
      seq: 1,
      state: {
        session: makeSession({ id: "sess-1", status: "running", queuePaused: false }),
        streams: [makeRootStream({ sessionId: "sess-1" })],
        events: [makeTurnEvent(1, "turn-1", "started")],
        queue: [],
        dialogs: [],
        projects: [],
        sandboxRestartRequired: false,
      },
    });

    const component = mount(App, {
      target: host,
      props: {
        stores,
        layout: new LayoutStore({ viewportWidth: 1365, storage: null }),
        autoStart: false,
      },
    });

    try {
      await flushAll();
      const primaryBtn = () =>
        host.querySelector<HTMLButtonElement>('[data-testid="composer-send"]')!;
      const continueHint = () =>
        host.querySelector<HTMLElement>('[data-testid="session-continue-hint"]');

      primaryBtn().click();
      await flushAll();
      stores.session.handleFrame({
        type: "session.events",
        subId,
        nodeId: "node-local",
        sessionId: "sess-1",
        nodeEpoch: "epoch-1",
        events: [
          makeSessionUpdateEvent(2, "stopping", true),
          makeTurnEvent(3, "turn-1", "interrupted"),
          makeSessionUpdateEvent(4, "interrupted", true),
        ],
      });
      await flushAll();

      // Available Continue shows single clean phrase with explicit separator and no duplicate pause
      expect(primaryBtn().dataset.action).toBe("continue");
      expect(primaryBtn().disabled).toBe(false);
      expect(continueHint()?.textContent?.trim()).toBe(
        "Процесс сессии остановлен. Стрелка отправит «Продолжай» и сохранит паузу очереди.",
      );

      // In-flight upload disables Continue -> hint must not promise "Продолжай"
      const uploadPromise = stores.composer.uploadFiles(
        "node-local",
        "sess-1",
        [new File(["data"], "pending.txt", { type: "text/plain" })],
        { supportsDedup: true },
      );
      await flushAll();

      expect(primaryBtn().dataset.action).toBe("continue");
      expect(primaryBtn().disabled).toBe(true);
      expect(continueHint()?.dataset.stopPhase).toBe("completed");
      expect(continueHint()?.textContent?.trim()).toBe(
        "Процесс сессии остановлен, очередь на паузе.",
      );
      expect(continueHint()?.textContent).not.toContain("Продолжай");

      // Failed upload still blocks Continue; dismissing completed banner hides hint until upload is removed
      rejectUpload(new ApiError(500, "internal_error", "Upload failed"));
      await uploadPromise;
      await flushAll();

      expect(primaryBtn().dataset.action).toBe("continue");
      expect(primaryBtn().disabled).toBe(true);
      expect(continueHint()?.textContent).not.toContain("Продолжай");

      stores.session.dismissStopError();
      await flushAll();
      expect(continueHint()).toBeNull();

      // Removing the failed upload re-enables Continue and restores the continue-hint banner cleanly
      const failedUploadId = stores.composer.getDraft("node-local", "sess-1").uploads[0]!.localId;
      stores.composer.removeUpload("node-local", "sess-1", failedUploadId);
      await flushAll();

      expect(primaryBtn().dataset.action).toBe("continue");
      expect(primaryBtn().disabled).toBe(false);
      expect(continueHint()?.dataset.stopPhase).toBe("continue-hint");
      expect(continueHint()?.textContent?.trim()).toBe(
        "Работа сессии прервана. Стрелка отправит «Продолжай» и сохранит паузу очереди.",
      );
    } finally {
      unmount(component);
    }
  });
});
