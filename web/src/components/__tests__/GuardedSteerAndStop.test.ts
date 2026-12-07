import { mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import App from "../../App.svelte";
import { createApiClient, type StreamEvent } from "../../gen/client.js";
import { ApiError, createZavodApi, type ZavodApi } from "../../lib/api.js";
import { LayoutStore } from "../../stores/layout.svelte.js";
import {
  activateSession,
  createTestStores,
  flushAll,
  makeRootStream,
  makeSession,
} from "./shellFixtures.js";

function activeTurnEvents(turnId = "turn-1", sessionId = "sess-1"): StreamEvent[] {
  return [
    {
      seq: 1,
      sessionId,
      streamId: "stream-root",
      turnId,
      createdAt: "2026-12-06T00:00:01Z",
      payload: { kind: "turn", status: "started" },
    },
  ];
}

function confirmedStopEvents(sessionId = "sess-1", startSeq = 2): StreamEvent[] {
  return [
    {
      seq: startSeq,
      sessionId,
      streamId: "stream-root",
      createdAt: "2026-12-06T00:00:02Z",
      payload: {
        kind: "session",
        action: "updated",
        session: makeSession({
          id: sessionId,
          status: "stopping",
          queuePaused: true,
        }),
      },
    },
    {
      seq: startSeq + 1,
      sessionId,
      streamId: "stream-root",
      createdAt: "2026-12-06T00:00:03Z",
      payload: {
        kind: "session",
        action: "updated",
        session: makeSession({
          id: sessionId,
          status: "interrupted",
          queuePaused: true,
        }),
      },
    },
  ];
}

function dispatchPointer(
  el: EventTarget,
  type: "pointerdown" | "pointerup",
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
  el.dispatchEvent(ev);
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

describe("Guarded /steer delivery, old-node fallback, hung request + Stop, Continue, and Settings modal", () => {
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

  it("sends real /steer payload with expectedTurnId by default and switches cleanly via Settings modal across sessions", async () => {
    const requests: Array<{
      method: string;
      pathname: string;
      key: string | null;
      body: unknown;
    }> = [];
    const fetchImpl = vi.fn(async (request: Request): Promise<Response> => {
      const url = new URL(request.url);
      const body = await request.json();
      const key = request.headers.get("Idempotency-Key");
      requests.push({ method: request.method, pathname: url.pathname, key, body });
      if (url.pathname.endsWith("/steer")) {
        return Response.json({
          commandId: key,
          mode: "steer",
          accepted: true,
          replayed: false,
          deliveryAttemptId: "att-steer-1",
          deliveryState: "delivered",
        });
      }
      return Response.json({
        commandId: key,
        mode: (body as { mode: string }).mode,
        accepted: true,
        replayed: false,
        deliveryState: "delivered",
      });
    });

    const api = createZavodApi(
      createApiClient({ baseUrl: "https://hub.example", fetch: fetchImpl }),
    );
    const stores = createTestStores({
      submitInput: api.submitInput,
      steerSession: api.steerSession,
    });
    activateSession(stores, activeTurnEvents("root-turn-7"), { status: "running" });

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
      const textarea = host.querySelector<HTMLTextAreaElement>(
        'textarea[aria-label="Message to agent"]',
      )!;
      const primaryBtn = () =>
        host.querySelector<HTMLButtonElement>('[data-testid="composer-send"]')!;

      // Default browser preference is steer -> sends POST /steer with canonical expectedTurnId
      textarea.value = "Check edge cases";
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      expect(primaryBtn().dataset.action).toBe("steer");

      textarea.dispatchEvent(
        new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }),
      );
      await flushAll();

      expect(requests).toHaveLength(1);
      expect(requests[0].pathname).toBe("/api/nodes/node-local/sessions/sess-1/steer");
      expect(requests[0].key).toBeTruthy();
      expect(requests[0].body).toEqual({
        expectedTurnId: "root-turn-7",
        text: "Check edge cases",
      });

      // One-shot Cmd+Enter sends queue via /input without mutating browser preference
      textarea.value = "Next task";
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      textarea.dispatchEvent(
        new KeyboardEvent("keydown", {
          key: "Enter",
          metaKey: true,
          bubbles: true,
          cancelable: true,
        }),
      );
      await flushAll();
      expect(requests[1].pathname).toBe("/api/nodes/node-local/sessions/sess-1/input");
      expect(requests[1].body).toEqual({ mode: "queue", text: "Next task" });
      expect(stores.preferences.busySubmitMode).toBe("steer");

      // Open Settings modal from sidebar footer, switch to queue via native select, close via Escape -> focus returns
      const settingsBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="sidebar-settings-btn"]',
      )!;
      settingsBtn.click();
      await flushAll();
      const modal = document.body.querySelector<HTMLElement>(
        '[data-testid="settings-modal"]',
      )!;
      expect(modal).not.toBeNull();
      expect(modal.querySelector("aside")).toBeNull();
      expect(modal.textContent).toContain("Отправка во время работы");
      expect(modal.textContent).toContain("⌘ Enter");
      expect(modal.textContent).not.toContain("между шагами");
      const modeSelect = modal.querySelector<HTMLSelectElement>(
        '[data-testid="pref-busy-mode-select"]',
      )!;
      expect(modeSelect).not.toBeNull();
      expect(modeSelect.value).toBe("steer");
      modeSelect.value = "queue";
      modeSelect.dispatchEvent(new Event("change", { bubbles: true }));
      await flushAll();
      expect(stores.preferences.busySubmitMode).toBe("queue");

      modal.dispatchEvent(
        new KeyboardEvent("keydown", { key: "Escape", bubbles: true }),
      );
      await flushAll();
      expect(document.body.querySelector('[data-testid="settings-modal"]')).toBeNull();
      expect(document.activeElement).toBe(settingsBtn);

      // Preference applies immediately to another session too
      activateSession(stores, activeTurnEvents("root-turn-9", "sess-2"), {
        id: "sess-2",
        status: "running",
      });
      await flushAll();
      textarea.value = "Queued in session 2";
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      expect(primaryBtn().dataset.action).toBe("queue");
    } finally {
      unmount(component);
    }
  });

  it.each([320, 1365])(
    "explains old owner lack of guarded steer and offers explicit Queue button without silent switch at %ipx",
    async (viewportWidth) => {
      const submitInput = vi.fn<ZavodApi["submitInput"]>(
        async (_n, _s, commandId, body) => ({
          commandId,
          mode: body.mode,
          accepted: true,
          replayed: false,
          deliveryState: "delivered",
        }),
      );
      const steerSession = vi.fn<ZavodApi["steerSession"]>();
      const stores = createTestStores({ submitInput, steerSession });
      stores.shell.nodes["node-local"] = {
        ...stores.shell.nodes["node-local"],
        supportsGuardedDelivery: false,
      };
      activateSession(stores, activeTurnEvents("turn-old"), { status: "running" });

      const component = mount(App, {
        target: host,
        props: {
          stores,
          layout: new LayoutStore({ viewportWidth, storage: null }),
          autoStart: false,
        },
      });

      try {
        await flushAll();
        const textarea = host.querySelector<HTMLTextAreaElement>(
          'textarea[aria-label="Message to agent"]',
        )!;
        textarea.value = "Old node message";
        textarea.dispatchEvent(new Event("input", { bubbles: true }));
        await flushAll();

        const primaryBtn = host.querySelector<HTMLButtonElement>(
          '[data-testid="composer-send"]',
        )!;
        expect(primaryBtn.dataset.action).toBe("steer");
        expect(primaryBtn.getAttribute("aria-disabled")).toBe("true");
        expect(stores.preferences.busySubmitMode).toBe("steer");

        const banner = host.querySelector<HTMLElement>(
          '[data-testid="steer-unavailable-banner"]',
        )!;
        expect(banner).not.toBeNull();
        expect(banner.textContent).toContain("не поддерживает безопасное уточнение");

        const queueBtn = banner.querySelector<HTMLButtonElement>(
          '[data-testid="steer-fallback-queue-btn"]',
        )!;
        expect(queueBtn).not.toBeNull();
        if (viewportWidth <= 960) {
          expect(queueBtn.className).toContain("min-h-[44px]");
          expect(queueBtn.className).toContain("min-w-[44px]");
        }

        queueBtn.click();
        await flushAll();

        expect(steerSession).not.toHaveBeenCalled();
        expect(submitInput).toHaveBeenCalledTimes(1);
        expect(submitInput.mock.calls[0][3]).toEqual({
          mode: "queue",
          text: "Old node message",
        });
        expect(stores.preferences.busySubmitMode).toBe("steer");
      } finally {
        unmount(component);
      }
    },
  );

  it("allows typing and stopping during a hung /steer response and ignores stale post-Stop HTTP 200 without clearing text or unpausing queue", async () => {
    let resolveSteer!: (
      res: Awaited<ReturnType<ZavodApi["steerSession"]>>,
    ) => void;
    const steerSession = vi.fn<ZavodApi["steerSession"]>(
      () =>
        new Promise((resolve) => {
          resolveSteer = resolve;
        }),
    );
    const stopSession = vi.fn<ZavodApi["stopSession"]>(async () => ({ ok: true }));
    const stores = createTestStores({ steerSession, stopSession });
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
        events: activeTurnEvents("turn-1"),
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
      const textarea = host.querySelector<HTMLTextAreaElement>(
        'textarea[aria-label="Message to agent"]',
      )!;
      textarea.value = "First steer";
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();

      // Start hung /steer request
      host
        .querySelector<HTMLButtonElement>('[data-testid="composer-send"]')!
        .click();
      await flushAll();
      expect(steerSession).toHaveBeenCalledTimes(1);
      const sentCommandId = steerSession.mock.calls[0][2];

      // User can STILL type while /steer is in flight and Stop is immediately available
      expect(textarea.readOnly).toBe(false);
      textarea.value = "Draft typed while waiting";
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();

      const stopDuringSubmitBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="submitting-stop-btn"]',
      )!;
      expect(stopDuringSubmitBtn).not.toBeNull();
      stopDuringSubmitBtn.click();
      await flushAll();
      expect(stopSession).toHaveBeenCalledTimes(1);

      // Authoritative WS confirms stopping+queuePaused -> interrupted+queuePaused
      stores.session.handleFrame({
        type: "session.events",
        subId,
        nodeId: "node-local",
        sessionId: "sess-1",
        nodeEpoch: "epoch-1",
        events: confirmedStopEvents("sess-1", 2),
      });
      await flushAll();

      // Late /steer HTTP 200 arrives AFTER Stop: must NOT wipe draft or unpause queue
      resolveSteer({
        commandId: sentCommandId,
        mode: "steer",
        accepted: true,
        replayed: false,
        deliveryState: "delivered",
      });
      await flushAll();

      expect(textarea.value).toBe("Draft typed while waiting");
      expect(stores.session.session?.queuePaused).toBe(true);
      expect(stores.session.session?.status).toBe("interrupted");
    } finally {
      unmount(component);
    }
  });

  it("never treats HTTP 200 not_sent or uncertain as confirmed success, and replays lost 502 steer with original expectedTurnId after turn change", async () => {
    const steerSession = vi
      .fn<ZavodApi["steerSession"]>()
      .mockImplementationOnce(async (_n, _s, commandId) => ({
        commandId,
        mode: "steer",
        accepted: true,
        replayed: false,
        deliveryAttemptId: "att-ns",
        deliveryState: "not_sent",
      }))
      .mockImplementationOnce(async (_n, _s, commandId) => ({
        commandId,
        mode: "steer",
        accepted: true,
        replayed: false,
        deliveryAttemptId: "att-unc",
        deliveryState: "uncertain",
      }))
      .mockRejectedValueOnce(
        new ApiError(502, "peer_outcome_uncertain", "Tunnel dropped"),
      )
      .mockImplementationOnce(async (_n, _s, commandId) => ({
        commandId,
        mode: "steer",
        accepted: true,
        replayed: true,
        deliveryAttemptId: "att-ok",
        deliveryState: "delivered",
      }));

    const stores = createTestStores({ steerSession });
    activateSession(stores, activeTurnEvents("turn-1"), { status: "running" });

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
      const textarea = host.querySelector<HTMLTextAreaElement>(
        'textarea[aria-label="Message to agent"]',
      )!;
      const primaryBtn = () =>
        host.querySelector<HTMLButtonElement>('[data-testid="composer-send"]')!;

      // 1. HTTP 200 with deliveryState: "not_sent" keeps text for editing
      textarea.value = "First attempt";
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      primaryBtn().click();
      await flushAll();
      expect(textarea.value).toBe("First attempt");
      expect(
        host.querySelector('[data-testid="session-submission-alert"]')?.textContent,
      ).toContain("Сообщение не отправлено");

      // 2. HTTP 200 with deliveryState: "uncertain" keeps text, shows owner-uncertain without blind retry
      textarea.value = "Second attempt";
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      primaryBtn().click();
      await flushAll();
      expect(textarea.value).toBe("Second attempt");
      const uncAlert = host.querySelector<HTMLElement>(
        '[data-testid="session-submission-alert"]',
      )!;
      expect(uncAlert.dataset.ownerUncertain).toBe("true");
      expect(uncAlert.querySelector('[data-testid="retry-same-id-btn"]')).toBeNull();
      stores.composer.discardPendingSubmission("node-local", "sess-1");
      await flushAll();

      // 3. 502 peer_outcome_uncertain -> turn changes to turn-2 -> Retry replays EXACT commandId & turn-1
      textarea.value = "Third attempt";
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      primaryBtn().click();
      await flushAll();
      const lostCommandId = steerSession.mock.calls[2][2];

      stores.session.events = [
        ...stores.session.events,
        {
          seq: 2,
          sessionId: "sess-1",
          streamId: "stream-root",
          turnId: "turn-1",
          createdAt: "2026-12-06T00:00:02Z",
          payload: { kind: "turn", status: "completed" },
        },
        {
          seq: 3,
          sessionId: "sess-1",
          streamId: "stream-root",
          turnId: "turn-2",
          createdAt: "2026-12-06T00:00:03Z",
          payload: { kind: "turn", status: "started" },
        },
      ];
      textarea.value = "New draft while retrying";
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();

      host
        .querySelector<HTMLButtonElement>('[data-testid="retry-same-id-btn"]')!
        .click();
      await flushAll();

      expect(steerSession).toHaveBeenCalledTimes(4);
      expect(steerSession.mock.calls[3][2]).toBe(lostCommandId);
      expect(steerSession.mock.calls[3][3]).toEqual({
        expectedTurnId: "turn-1",
        text: "Third attempt",
      });
      expect(textarea.value).toBe("New draft while retrying");
    } finally {
      unmount(component);
    }
  });

  it("handles Stop loss + reconciliation, shows explicit Continue only after confirmed Stop, sends exact 'Продолжай', preserves queuePaused, and hides Continue for historical interruptions", async () => {
    const stopSession = vi
      .fn<ZavodApi["stopSession"]>()
      .mockRejectedValueOnce(
        new ApiError(502, "peer_outcome_uncertain", "Stop response lost"),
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
    const sendSpy = vi.spyOn(stores.ws, "send").mockReturnValue(true);
    let now = 10_000;
    const nowSpy = vi.spyOn(Date, "now").mockImplementation(() => now);

    // 1. Historical interrupted session must NOT show Continue
    const subHist = stores.session.open("node-local", "sess-hist");
    stores.session.handleFrame({
      type: "session.snapshot",
      subId: subHist,
      nodeId: "node-local",
      sessionId: "sess-hist",
      nodeEpoch: "epoch-1",
      seq: 1,
      state: {
        session: makeSession({
          id: "sess-hist",
          status: "interrupted",
          queuePaused: true,
        }),
        streams: [makeRootStream({ sessionId: "sess-hist" })],
        events: [],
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
      expect(primaryBtn().dataset.action).toBe("send");
      expect(primaryBtn().disabled).toBe(true);

      // 2. Running session -> Stop loses response (502) -> Reconcile -> Snapshot confirms interrupted + queuePaused
      const subLive = stores.session.open("node-local", "sess-live");
      stores.session.handleFrame({
        type: "session.snapshot",
        subId: subLive,
        nodeId: "node-local",
        sessionId: "sess-live",
        nodeEpoch: "epoch-1",
        seq: 1,
        state: {
          session: makeSession({
            id: "sess-live",
            status: "running",
            queuePaused: false,
          }),
          streams: [makeRootStream({ sessionId: "sess-live" })],
          events: activeTurnEvents("turn-live", "sess-live"),
          queue: [],
          dialogs: [],
          projects: [],
          sandboxRestartRequired: false,
        },
      });
      await flushAll();

      expect(primaryBtn().dataset.action).toBe("stop");
      primaryBtn().click();
      await flushAll();

      const stopAlert = host.querySelector<HTMLElement>(
        '[data-testid="session-stop-error"]',
      )!;
      expect(stopAlert.dataset.stopPhase).toBe("uncertain");
      const reconcileBtn = stopAlert.querySelector<HTMLButtonElement>(
        '[data-testid="stop-reconcile-btn"]',
      )!;
      reconcileBtn.click();
      await flushAll();
      expect(sendSpy).toHaveBeenCalled();

      // Snapshot arrives confirming Stop transition (stopping+queuePaused -> interrupted)
      const stoppedEvents = [
        ...activeTurnEvents("turn-live", "sess-live"),
        ...confirmedStopEvents("sess-live", 2),
      ];
      stores.session.handleFrame({
        type: "session.snapshot",
        subId: stores.session.activeSubId!,
        nodeId: "node-local",
        sessionId: "sess-live",
        nodeEpoch: "epoch-1",
        seq: 3,
        state: {
          session: makeSession({
            id: "sess-live",
            status: "interrupted",
            queuePaused: true,
          }),
          streams: [makeRootStream({ sessionId: "sess-live" })],
          events: stoppedEvents,
          queue: [],
          dialogs: [],
          projects: [],
          sandboxRestartRequired: false,
        },
      });
      await flushAll();

      expect(primaryBtn().dataset.action).toBe("continue");
      expect(primaryBtn().getAttribute("aria-label")).toBe("Отправить «Продолжай»");
      expect(primaryBtn().disabled).toBe(false);
      // Unconfirmed Stop warning stays separately until explicitly dismissed
      expect(
        host.querySelector<HTMLElement>('[data-testid="session-stop-error"]')?.dataset
          .stopPhase,
      ).toBe("uncertain");
      // Continue hint remains visible with stable DOM addressing and explains both the text
      // and preserved queue pause without attributing the interruption to our unconfirmed Stop command
      const continueHint = host.querySelector<HTMLElement>(
        '[data-testid="session-continue-hint"]',
      );
      expect(continueHint?.dataset.stopPhase).toBe("continue-hint");
      expect(continueHint?.textContent).toContain("Продолжай");
      expect(continueHint?.textContent).toContain("паузу очереди");
      expect(continueHint?.textContent).not.toContain("Процесс сессии остановлен");

      // Leaving to another session and returning restores Continue from snapshot history
      const subOther = stores.session.open("node-local", "sess-other");
      stores.session.handleFrame({
        type: "session.snapshot",
        subId: subOther,
        nodeId: "node-local",
        sessionId: "sess-other",
        nodeEpoch: "epoch-1",
        seq: 1,
        state: {
          session: makeSession({ id: "sess-other", status: "idle" }),
          streams: [makeRootStream({ sessionId: "sess-other" })],
          events: [],
          queue: [],
          dialogs: [],
          projects: [],
          sandboxRestartRequired: false,
        },
      });
      await flushAll();
      expect(primaryBtn().dataset.action).toBe("send");

      const subReturn = stores.session.open("node-local", "sess-live");
      stores.session.handleFrame({
        type: "session.snapshot",
        subId: subReturn,
        nodeId: "node-local",
        sessionId: "sess-live",
        nodeEpoch: "epoch-1",
        seq: 3,
        state: {
          session: makeSession({
            id: "sess-live",
            status: "interrupted",
            queuePaused: true,
          }),
          streams: [makeRootStream({ sessionId: "sess-live" })],
          events: stoppedEvents,
          queue: [],
          dialogs: [],
          projects: [],
          sandboxRestartRequired: false,
        },
      });
      await flushAll();
      expect(primaryBtn().dataset.action).toBe("continue");
      expect(
        host.querySelector('[data-testid="session-continue-hint"]')?.textContent,
      ).toContain("Продолжай");
      expect(
        host.querySelector('[data-testid="session-continue-hint"]')?.textContent,
      ).toContain("паузу очереди");

      // Immediate accidental click right after Stop is blocked by the action-change guard;
      // deliberate click after guard window sends exact visible "Продолжай" via /input without calling resumeQueue
      primaryBtn().click();
      await flushAll();
      expect(submitInput).not.toHaveBeenCalled();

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

  it("preserves Continue across reload and failed click, handles pre-HTTP stop confirmation, and clears old stop errors on new activity", async () => {
    let rejectStop!: (err: unknown) => void;
    const stopSession = vi.fn<ZavodApi["stopSession"]>(
      () =>
        new Promise((_resolve, reject) => {
          rejectStop = reject;
        }),
    );
    const submitInput = vi
      .fn<ZavodApi["submitInput"]>()
      .mockRejectedValueOnce(new ApiError(403, "forbidden", "Denied"));
    const stores = createTestStores({ stopSession, submitInput });
    vi.spyOn(stores.ws, "send").mockReturnValue(true);

    // WS delivers interrupted BEFORE HTTP stop rejects -> owner state is confirmedStop,
    // while unkeyed HTTP 502 keeps stopPhase "uncertain" so delayed-Stop risk is not hidden.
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
        events: activeTurnEvents("turn-1"),
        queue: [],
        dialogs: [],
        projects: [],
        sandboxRestartRequired: false,
      },
    });

    const stopPromise = stores.session.stop();
    stores.session.handleFrame({
      type: "session.events",
      subId,
      nodeId: "node-local",
      sessionId: "sess-1",
      nodeEpoch: "epoch-1",
      events: confirmedStopEvents("sess-1", 2),
    });
    expect(stores.session.stopPhase).toBe("requesting");
    expect(stores.session.confirmedStop).toBe(true);

    rejectStop(new ApiError(502, "peer_outcome_uncertain", "Late tunnel drop"));
    await stopPromise;

    expect(stores.session.stopPhase).toBe("uncertain");
    expect(stores.session.stopError).not.toBeNull();
    expect(stores.session.confirmedStop).toBe(true);

    // Mount fresh App to simulate page reload / second client with snapshot history
    const reloadStopSession = vi
      .fn<ZavodApi["stopSession"]>()
      .mockRejectedValueOnce(new ApiError(403, "forbidden", "Denied"));
    const reloadedStores = createTestStores({ submitInput, stopSession: reloadStopSession });
    vi.spyOn(reloadedStores.ws, "send").mockReturnValue(true);
    const subReload = reloadedStores.session.open("node-local", "sess-1");
    reloadedStores.session.handleFrame({
      type: "session.snapshot",
      subId: subReload,
      nodeId: "node-local",
      sessionId: "sess-1",
      nodeEpoch: "epoch-1",
      seq: 3,
      state: {
        session: makeSession({ id: "sess-1", status: "interrupted", queuePaused: true }),
        streams: [makeRootStream({ sessionId: "sess-1" })],
        events: [...activeTurnEvents("turn-1"), ...confirmedStopEvents("sess-1", 2)],
        queue: [],
        dialogs: [],
        projects: [],
        sandboxRestartRequired: false,
      },
    });

    const component = mount(App, {
      target: host,
      props: {
        stores: reloadedStores,
        layout: new LayoutStore({ viewportWidth: 1365, storage: null }),
        autoStart: false,
      },
    });

    try {
      await flushAll();
      const primaryBtn = () =>
        host.querySelector<HTMLButtonElement>('[data-testid="composer-send"]')!;
      expect(primaryBtn().dataset.action).toBe("continue");

      // Failed Continue click must NOT erase Stop proof
      primaryBtn().click();
      await flushAll();
      expect(submitInput).toHaveBeenCalledTimes(1);
      expect(primaryBtn().dataset.action).toBe("continue");

      // Definitive stop error is cleared by new running activity and Continue hides
      await reloadedStores.session.stop();
      await flushAll();
      expect(reloadedStores.session.stopPhase).toBe("failed");
      expect(reloadedStores.session.stopError).not.toBeNull();
      reloadedStores.session.handleFrame({
        type: "session.events",
        subId: subReload,
        nodeId: "node-local",
        sessionId: "sess-1",
        nodeEpoch: "epoch-1",
        events: [
          {
            seq: 4,
            sessionId: "sess-1",
            streamId: "stream-root",
            createdAt: "2026-12-06T00:00:04Z",
            payload: {
              kind: "session",
              action: "updated",
              session: makeSession({ id: "sess-1", status: "running", queuePaused: true }),
            },
          },
        ],
      });
      await flushAll();
      expect(reloadedStores.session.stopPhase).toBe("idle");
      expect(reloadedStores.session.stopError).toBeNull();
      expect(reloadedStores.session.confirmedStop).toBe(false);
      expect(primaryBtn().dataset.action).toBe("stop");
    } finally {
      unmount(component);
    }
  });

  it("cancels stale pointer/keyboard/menu gestures on turn change without blocking genuine follow-up clicks or deliberate edits", async () => {
    const steerSession = vi.fn<ZavodApi["steerSession"]>(async (_n, _s, commandId) => ({
      commandId,
      mode: "steer",
      accepted: true,
      replayed: false,
      deliveryState: "delivered",
    }));
    const stopSession = vi.fn<ZavodApi["stopSession"]>(async () => ({ ok: true }));
    const stores = createTestStores({ steerSession, stopSession });
    activateSession(stores, activeTurnEvents("turn-1"), { status: "running" });

    let now = 20_000;
    const nowSpy = vi.spyOn(Date, "now").mockImplementation(() => now);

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
      const textarea = host.querySelector<HTMLTextAreaElement>(
        'textarea[aria-label="Message to agent"]',
      )!;
      const primaryBtn = () =>
        host.querySelector<HTMLButtonElement>('[data-testid="composer-send"]')!;

      textarea.value = "Steer for turn 1";
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      expect(primaryBtn().dataset.action).toBe("steer");

      // 1. Pointerdown on turn-1 -> turn switches to turn-2 before release -> stale click MUST NOT fire
      dispatchPointer(primaryBtn(), "pointerdown", { pointerType: "mouse", pointerId: 1 });
      stores.session.events = [
        ...stores.session.events,
        {
          seq: 2,
          sessionId: "sess-1",
          streamId: "stream-root",
          turnId: "turn-1",
          createdAt: "2026-12-06T00:00:02Z",
          payload: { kind: "turn", status: "completed" },
        },
        {
          seq: 3,
          sessionId: "sess-1",
          streamId: "stream-root",
          turnId: "turn-2",
          createdAt: "2026-12-06T00:00:03Z",
          payload: { kind: "turn", status: "started" },
        },
      ];
      await flushAll();
      dispatchPointer(primaryBtn(), "pointerup", { pointerType: "mouse", pointerId: 1 });
      primaryBtn().dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, detail: 1 }));
      await flushAll();
      expect(steerSession).not.toHaveBeenCalled();

      // 2. Open one-shot menu on turn-2 -> turn switches to turn-3 -> menu closes without executing
      primaryBtn().dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true }));
      await flushAll();
      expect(document.body.querySelector('[data-testid="composer-actions"]')).not.toBeNull();
      stores.session.events = [
        ...stores.session.events,
        {
          seq: 4,
          sessionId: "sess-1",
          streamId: "stream-root",
          turnId: "turn-2",
          createdAt: "2026-12-06T00:00:04Z",
          payload: { kind: "turn", status: "completed" },
        },
        {
          seq: 5,
          sessionId: "sess-1",
          streamId: "stream-root",
          turnId: "turn-3",
          createdAt: "2026-12-06T00:00:05Z",
          payload: { kind: "turn", status: "started" },
        },
      ];
      await flushAll();
      expect(document.body.querySelector('[data-testid="composer-actions"]')).toBeNull();
      expect(stopSession).not.toHaveBeenCalled();

      // 3. Keyboard Enter on primary button during turn-3 -> turn switches to turn-4 before click -> blocked
      primaryBtn().focus();
      primaryBtn().dispatchEvent(
        new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }),
      );
      stores.session.events = [
        ...stores.session.events,
        {
          seq: 6,
          sessionId: "sess-1",
          streamId: "stream-root",
          turnId: "turn-3",
          createdAt: "2026-12-06T00:00:06Z",
          payload: { kind: "turn", status: "completed" },
        },
        {
          seq: 7,
          sessionId: "sess-1",
          streamId: "stream-root",
          turnId: "turn-4",
          createdAt: "2026-12-06T00:00:07Z",
          payload: { kind: "turn", status: "started" },
        },
      ];
      await flushAll();
      primaryBtn().click();
      await flushAll();
      expect(steerSession).not.toHaveBeenCalled();

      // 4. Genuine separate click on turn-4 succeeds and targets turn-4
      dispatchPointer(primaryBtn(), "pointerdown", { pointerType: "mouse", pointerId: 2 });
      dispatchPointer(primaryBtn(), "pointerup", { pointerType: "mouse", pointerId: 2 });
      primaryBtn().dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, detail: 1 }));
      await flushAll();
      expect(steerSession).toHaveBeenCalledTimes(1);
      expect(steerSession.mock.calls[0][3]).toEqual({
        expectedTurnId: "turn-4",
        text: "Steer for turn 1",
      });

      // 5. After steer clears draft -> button flips to Stop; immediate accidental click is blocked,
      //    but typing new text clears the guard so deliberate click within 400ms works!
      expect(primaryBtn().dataset.action).toBe("stop");
      primaryBtn().dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, detail: 1 }));
      await flushAll();
      expect(stopSession).not.toHaveBeenCalled();

      now += 100;
      textarea.value = "Deliberate follow-up";
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      expect(primaryBtn().dataset.action).toBe("steer");
      primaryBtn().dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, detail: 1 }));
      await flushAll();
      expect(steerSession).toHaveBeenCalledTimes(2);
      expect(steerSession.mock.calls[1][3]).toEqual({
        expectedTurnId: "turn-4",
        text: "Deliberate follow-up",
      });
    } finally {
      nowSpy.mockRestore();
      unmount(component);
    }
  });
});
