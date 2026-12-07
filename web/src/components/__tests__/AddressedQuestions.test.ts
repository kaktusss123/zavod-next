import { mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import App from "../../App.svelte";
import type { Dialog, Schemas, StreamEvent } from "../../gen/client.js";
import { ApiError, type ZavodApi } from "../../lib/api.js";
import { LayoutStore } from "../../stores/layout.svelte.js";
import { installReadingGeometryMock } from "./readingGeometryMock.js";
import {
  activateSession,
  createTestStores,
  findTextareaByLabel,
  flushAll,
  makeRootStream,
  makeSession,
} from "./shellFixtures.js";

function makeQuestionDialog(overrides: Partial<Dialog> = {}): Dialog {
  return {
    requestId: "q-1",
    sessionId: "sess-1",
    streamId: "stream-root",
    kind: "user_input",
    schemaJson: {
      type: "object",
      required: ["answers"],
      properties: { answers: { type: "object" } },
    },
    payloadJson: {
      questions: [
        {
          id: "target",
          header: "Стенд",
          question: "На какой стенд выкатить сборку?",
          options: [
            { label: "staging", description: "Предрелизный стенд" },
            { label: "prod", description: "Боевой трафик" },
          ],
          isOther: true,
        },
      ],
    },
    state: "pending",
    createdAt: "2026-12-07T00:00:00Z",
    ...overrides,
  };
}

describe("Addressed questions UI, series, keyboard/IME, recovery, secrets, and history", () => {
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

  it("handles independent question series without waiting for network, guards double-click at same point, preserves composer draft/focus, and supports defer/return", async () => {
    let rejectQ1!: (err: unknown) => void;
    let resolveQ2!: (res: Schemas["RespondDialogResponse"]) => void;
    const respondDialog = vi
      .fn<ZavodApi["respondDialog"]>()
      .mockImplementationOnce(
        () =>
          new Promise((_res, rej) => {
            rejectQ1 = rej;
          }),
      )
      .mockImplementationOnce(
        () =>
          new Promise((res) => {
            resolveQ2 = res;
          }),
      );

    let now = 10_000;
    vi.spyOn(Date, "now").mockImplementation(() => now);

    const stores = createTestStores({ respondDialog });
    activateSession(stores, [], { status: "waiting_input" });
    stores.composer.setDraftText("node-local", "sess-1", "Main draft stays safe");
    const q1 = makeQuestionDialog({ requestId: "q-1" });
    const q2 = makeQuestionDialog({
      requestId: "q-2",
      payloadJson: {
        questions: [
          {
            id: "region",
            question: "Выберите регион",
            options: [
              { label: "eu-west", description: "Европа" },
              { label: "us-east", description: "США" },
            ],
            isOther: false,
          },
        ],
      },
    });
    stores.session.dialogs = [q1];

    const layout = new LayoutStore({ viewportWidth: 1340, storage: null });
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();

      // Main composer textarea can keep focus — arriving question must NOT steal it
      const composerTextarea = host.querySelector<HTMLTextAreaElement>(
        'textarea[aria-label="Message to agent"]',
      )!;
      composerTextarea.focus();
      expect(document.activeElement).toBe(composerTextarea);

      // Single question: NO series counter, description visible without hover
      const dock = host.querySelector<HTMLElement>('[data-testid="question-dock"]')!;
      expect(dock).not.toBeNull();
      expect(host.querySelector('[data-testid="question-series-counter"]')).toBeNull();
      expect(dock.textContent).toContain("Предрелизный стенд");
      expect(document.activeElement).toBe(composerTextarea);

      // Defer («Позже») and return without losing composer draft
      host.querySelector<HTMLButtonElement>('[data-testid="question-defer-btn"]')!.click();
      await flushAll();
      expect(host.querySelector('[data-testid="question-dock"]')).toBeNull();
      expect(host.querySelector('[data-testid="question-deferred-bar"]')).not.toBeNull();
      expect(stores.composer.getDraft("node-local", "sess-1").text).toBe(
        "Main draft stays safe",
      );

      host.querySelector<HTMLButtonElement>('[data-testid="question-restore-btn"]')!.click();
      await flushAll();
      expect(host.querySelector('[data-testid="question-dock"]')).not.toBeNull();

      // Second independent question arrives -> series counter appears
      stores.session.dialogs = [q1, q2];
      await flushAll();
      expect(
        host.querySelector('[data-testid="question-series-counter"]')?.textContent,
      ).toContain("Вопрос 1 из 2");

      // Click Q1 option -> immediately advances to Q2 without waiting for Q1 network response
      const q1Opt = host.querySelector<HTMLButtonElement>(
        'button[data-question-option="staging"]',
      )!;
      q1Opt.dispatchEvent(
        new MouseEvent("click", { bubbles: true, clientX: 200, clientY: 500, detail: 1 }),
      );
      await flushAll();

      expect(respondDialog).toHaveBeenCalledTimes(1);
      expect(respondDialog.mock.calls[0][2]).toBe("q-1");
      expect(
        host.querySelector<HTMLElement>('[data-testid="question-dock"]')?.dataset.dialogId,
      ).toBe("q-2");
      // Q2 has isOther: false -> no free-text input rendered
      expect(host.querySelector('textarea[aria-label^="Свой ответ"]')).toBeNull();

      // Immediate accidental second click at the same coordinates on Q2 is BLOCKED
      now += 100;
      const q2Opt = host.querySelector<HTMLButtonElement>(
        'button[data-question-option="eu-west"]',
      )!;
      q2Opt.dispatchEvent(
        new MouseEvent("click", { bubbles: true, clientX: 204, clientY: 502, detail: 1 }),
      );
      await flushAll();
      expect(respondDialog).toHaveBeenCalledTimes(1);

      // Delayed failure of Q1 before delivery does NOT reset or cover Q2; shows return-to-edit notice
      rejectQ1(new ApiError(503, "node_offline", "Node offline"));
      await flushAll();
      expect(
        host.querySelector<HTMLElement>('[data-testid="question-dock"]')?.dataset.dialogId,
      ).toBe("q-2");
      const failedNotice = host.querySelector<HTMLElement>(
        '[data-testid="question-failed-notice"]',
      )!;
      expect(failedNotice).not.toBeNull();
      expect(failedNotice.dataset.dialogId).toBe("q-1");

      // After cooldown, clicking Q2 sends Q2
      now += 500;
      q2Opt.dispatchEvent(
        new MouseEvent("click", { bubbles: true, clientX: 204, clientY: 502, detail: 1 }),
      );
      await flushAll();
      expect(respondDialog).toHaveBeenCalledTimes(2);
      expect(respondDialog.mock.calls[1][2]).toBe("q-2");

      resolveQ2({
        commandId: respondDialog.mock.calls[1][3],
        requestId: "q-2",
        replayed: false,
        state: "answered",
        deliveryState: "delivered",
      });
      await flushAll();

      // Q1 is now the remaining open failed question and stays editable with its error
      expect(
        host.querySelector<HTMLElement>('[data-testid="question-dock"]')?.dataset.dialogId,
      ).toBe("q-1");
      expect(host.querySelector('[data-testid="question-inline-error"]')).not.toBeNull();
      expect(stores.composer.getDraft("node-local", "sess-1").text).toBe(
        "Main draft stays safe",
      );
    } finally {
      unmount(component);
    }
  });

  it("validates compound form as one request, respects Enter / Shift+Enter / IME / repeat, and works on 320px viewport", async () => {
    const respondDialog = vi
      .fn<ZavodApi["respondDialog"]>()
      .mockResolvedValue({
        commandId: "cmd-compound",
        requestId: "q-compound",
        replayed: false,
        state: "answered",
        deliveryState: "delivered",
      });

    const stores = createTestStores({ respondDialog });
    activateSession(stores, [], { status: "waiting_input" });
    stores.session.dialogs = [
      makeQuestionDialog({
        requestId: "q-compound",
        payloadJson: {
          prompt: "Что проверить перед завершением?",
          questions: [
            { id: "scenarios", question: "Какие сценарии важны?" },
            { id: "where", question: "Где проверить?" },
          ],
        },
      }),
    ];

    const layout = new LayoutStore({ viewportWidth: 320, storage: null });
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();

      const field1 = findTextareaByLabel(host, "Какие сценарии важны?");
      const field2 = findTextareaByLabel(host, "Где проверить?");

      // Dialogs live in their own bounded scroll region separate from composer-region
      const dialogsRegion = host.querySelector<HTMLElement>(
        '[data-testid="dialogs-region"]',
      )!;
      const composerRegion = host.querySelector<HTMLElement>(
        '[data-testid="composer-region"]',
      )!;
      expect(dialogsRegion).not.toBeNull();
      expect(composerRegion.contains(dialogsRegion)).toBe(false);
      expect(dialogsRegion.className).toContain("overflow-y-auto");
      expect(dialogsRegion.className).toContain("overscroll-contain");
      expect(dialogsRegion.className).toContain("max-h-[min(54%,calc(100%-176px),360px)]");

      // Phone touch target on «Позже» is at least 44px
      const deferBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="question-defer-btn"]',
      )!;
      expect(deferBtn.className).toContain("min-h-[44px]");

      // Submitting with missing second field fails validation and does NOT call API
      field1.value = "Оплата";
      field1.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      host.querySelector<HTMLButtonElement>('[data-testid="question-submit-btn"]')!.click();
      await flushAll();
      expect(respondDialog).not.toHaveBeenCalled();
      expect(
        host.querySelector('[data-testid="question-inline-error"]')?.textContent,
      ).toContain("Где проверить?");

      // Fill second field; Shift+Enter, IME composing, and repeat Enter must NOT submit
      field2.value = "Chromium 320";
      field2.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();

      field2.dispatchEvent(
        new KeyboardEvent("keydown", { key: "Enter", shiftKey: true, bubbles: true }),
      );
      field2.dispatchEvent(
        new KeyboardEvent("keydown", { key: "Enter", repeat: true, bubbles: true }),
      );
      field2.dispatchEvent(new Event("compositionstart", { bubbles: true }));
      field2.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
      field2.dispatchEvent(new Event("compositionend", { bubbles: true }));
      await flushAll();
      expect(respondDialog).not.toHaveBeenCalled();

      // Plain Enter submits the entire compound form in one request
      field2.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
      await flushAll();

      expect(respondDialog).toHaveBeenCalledTimes(1);
      expect(respondDialog.mock.calls[0][4]).toEqual({
        answers: {
          scenarios: { answers: ["Оплата"] },
          where: { answers: ["Chromium 320"] },
        },
      });
    } finally {
      unmount(component);
    }
  });

  it("handles 502 retry with same key, owner uncertain clarification without replacing composer draft, secret blocking, permissions compatibility, and feed history", async () => {
    const geometry = installReadingGeometryMock();
    const respondDialog = vi
      .fn<ZavodApi["respondDialog"]>()
      .mockRejectedValueOnce(new ApiError(502, "peer_outcome_uncertain", "Tunnel dropped"))
      .mockResolvedValueOnce({
        commandId: "replayed",
        requestId: "q-502",
        replayed: true,
        state: "answered",
        deliveryState: "delivered",
      })
      .mockResolvedValueOnce({
        commandId: "perm-cmd",
        requestId: "perm-1",
        replayed: false,
        state: "answered",
        deliveryState: "delivered",
      });
    const submitInput = vi
      .fn<ZavodApi["submitInput"]>()
      .mockRejectedValueOnce(
        new ApiError(502, "peer_outcome_uncertain", "Clarification dropped"),
      )
      .mockResolvedValueOnce({
        commandId: "clarify-cmd",
        mode: "send",
        accepted: true,
        replayed: true,
        deliveryState: "delivered",
      });

    const stores = createTestStores({ respondDialog, submitInput });
    // Set written_to_stdin capability to verify honest history labeling
    stores.shell.nodes["node-local"].capabilities[0].dialogAnswerMode =
      "written_to_stdin";

    const q502 = makeQuestionDialog({ requestId: "q-502" });
    const qUncertain = makeQuestionDialog({
      requestId: "q-uncertain",
      state: "uncertain",
      answerJson: { answers: { target: { answers: ["staging"] } } },
    });
    const qSecret = makeQuestionDialog({
      requestId: "q-secret",
      payloadJson: {
        questions: [{ id: "key", header: "Ключ", question: "API key", isSecret: true }],
      },
    });
    const permDialog: Dialog = {
      requestId: "perm-1",
      sessionId: "sess-1",
      streamId: "stream-root",
      kind: "permissions",
      schemaJson: {},
      payloadJson: { reason: "Allow file write", permissions: { fs: true } },
      state: "pending",
      createdAt: "2026-12-07T00:00:05Z",
    };

    const historyEvents: StreamEvent[] = [
      {
        seq: 1,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "turn-1",
        createdAt: "2026-12-07T00:00:01Z",
        payload: {
          kind: "dialog",
          dialog: makeQuestionDialog({
            requestId: "q-hist-1",
            state: "answered",
            answerJson: { answers: { target: { answers: ["staging"] } } },
          }),
        },
      },
      {
        seq: 2,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "turn-1",
        createdAt: "2026-12-07T00:00:02Z",
        payload: {
          kind: "dialog",
          dialog: makeQuestionDialog({
            requestId: "q-hist-2",
            state: "answered",
            payloadJson: {
              questions: [{ id: "sec", question: "Секрет", isSecret: true }],
            },
            answerJson: { answers: { sec: { answers: ["TOP-SECRET-999"] } } },
          }),
        },
      },
    ];

    const subId = stores.session.open("node-local", "sess-1");
    stores.session.handleFrame({
      type: "session.snapshot",
      subId,
      nodeId: "node-local",
      sessionId: "sess-1",
      nodeEpoch: "epoch-1",
      seq: 2,
      state: {
        session: makeSession({ id: "sess-1", status: "waiting_input" }),
        streams: [makeRootStream({ sessionId: "sess-1" })],
        events: historyEvents,
        queue: [],
        dialogs: [q502, qUncertain, permDialog],
        projects: [],
        sandboxRestartRequired: false,
      },
    });
    stores.composer.setDraftText("node-local", "sess-1", "Untouched composer draft");

    const layout = new LayoutStore({ viewportWidth: 1340, storage: null });
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();

      // History shows series summary with honest written_to_stdin label and redacts secret
      const historyCard = host.querySelector('[data-testid="dialog-history-card"]');
      expect(historyCard?.textContent).toContain("Записано в процесс");
      expect(historyCard?.textContent).toContain("Скрытый ответ");
      expect(historyCard?.textContent).not.toContain("TOP-SECRET-999");

      // Trigger 502 on q-502 -> shows explicit same-key retry button
      host
        .querySelector<HTMLButtonElement>('button[data-question-option="staging"]')!
        .click();
      await flushAll();

      const firstKey = respondDialog.mock.calls[0][3];
      const retryBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="question-retry-same-key-btn"]',
      )!;
      expect(retryBtn).not.toBeNull();
      retryBtn.click();
      await flushAll();
      expect(respondDialog).toHaveBeenCalledTimes(2);
      expect(respondDialog.mock.calls[1][3]).toBe(firstKey);
      expect(respondDialog.mock.calls[1][4]).toEqual(respondDialog.mock.calls[0][4]);

      // Owner uncertain notice offers separate editable clarification with Stop hint
      const uncertainNotice = host.querySelector<HTMLElement>(
        '[data-testid="question-owner-uncertain"]',
      )!;
      expect(uncertainNotice.textContent).toContain("остановка процесса сессии");
      uncertainNotice
        .querySelector<HTMLButtonElement>('[data-testid="question-clarification-toggle-btn"]')!
        .click();
      await flushAll();
      const clarifyInput = uncertainNotice.querySelector<HTMLTextAreaElement>(
        '[data-testid="question-clarification-input"]',
      )!;
      const clarifySendBtn = () =>
        uncertainNotice.querySelector<HTMLButtonElement>(
          '[data-testid="question-clarification-send-btn"]',
        )!;
      clarifyInput.value = "   \n\t ";
      clarifyInput.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      expect(clarifySendBtn().disabled).toBe(true);

      const exactClarification = "  Уточнение: staging\n  ";
      clarifyInput.value = exactClarification;
      clarifyInput.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      clarifySendBtn().click();
      await flushAll();
      expect(submitInput).toHaveBeenCalledTimes(1);
      const clarifyKey = submitInput.mock.calls[0][2];
      expect(submitInput.mock.calls[0][3]).toMatchObject({ text: exactClarification });

      // On 502 drop, explicit same-key retry button replays exact key & body without touching main draft
      const clarifyRetryBtn = uncertainNotice.querySelector<HTMLButtonElement>(
        '[data-testid="question-clarification-retry-btn"]',
      )!;
      expect(clarifyRetryBtn).not.toBeNull();
      clarifyRetryBtn.click();
      await flushAll();
      expect(submitInput).toHaveBeenCalledTimes(2);
      expect(submitInput.mock.calls[1][2]).toBe(clarifyKey);
      expect(submitInput.mock.calls[1][3]).toEqual(submitInput.mock.calls[0][3]);
      expect(uncertainNotice.textContent).toContain("Уточнение отправлено.");

      // Editing only indentation clears the "sent" indicator
      clarifyInput.value = "Уточнение: staging";
      clarifyInput.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      expect(uncertainNotice.textContent).not.toContain("Уточнение отправлено.");
      expect(stores.composer.getDraft("node-local", "sess-1").text).toBe(
        "Untouched composer draft",
      );

      // Dismissing owner_uncertain notice keeps it hidden across subsequent resubscribes
      uncertainNotice
        .querySelector<HTMLButtonElement>('[data-testid="question-dismiss-uncertain-btn"]')!
        .click();
      await flushAll();
      expect(host.querySelector('[data-testid="question-owner-uncertain"]')).toBeNull();
      stores.dialogs.reconcileWithSession(
        "node-local",
        "sess-1",
        [qUncertain],
        historyEvents,
      );
      await flushAll();
      expect(host.querySelector('[data-testid="question-owner-uncertain"]')).toBeNull();

      // Existing permissions dialog still works untouched
      const denyBtn = Array.from(host.querySelectorAll("button")).find(
        (b) => b.textContent?.trim() === "Deny",
      )!;
      expect(denyBtn).not.toBeNull();
      denyBtn.click();
      await flushAll();
      expect(respondDialog).toHaveBeenCalledTimes(3);
      expect(respondDialog.mock.calls[2][2]).toBe("perm-1");

      // Secret question blocks plaintext input
      stores.session.dialogs = [qSecret];
      await flushAll();
      expect(host.querySelector('[data-secret-blocked="true"]')).not.toBeNull();
      expect(host.querySelector('[data-testid="question-submit-btn"]')).toBeNull();
    } finally {
      unmount(component);
      geometry.restore();
    }
  });

  it("does not reactivate answered questions when two HTTP receipts arrive before delayed WS frames", async () => {
    const respondDialog = vi
      .fn<ZavodApi["respondDialog"]>()
      .mockImplementation(async (_nodeId, _sessionId, requestId, commandId) => ({
        commandId,
        requestId,
        replayed: false,
        state: "answered",
        deliveryState: "delivered",
      }));

    let now = 20_000;
    vi.spyOn(Date, "now").mockImplementation(() => now);

    const stores = createTestStores({ respondDialog });
    const subId = stores.session.open("node-local", "sess-1");
    const q1 = makeQuestionDialog({ requestId: "q-1" });
    const q2 = makeQuestionDialog({
      requestId: "q-2",
      payloadJson: {
        questions: [
          {
            id: "region",
            question: "Выберите регион",
            options: [{ label: "eu-west" }, { label: "us-east" }],
            isOther: false,
          },
        ],
      },
    });
    stores.session.handleFrame({
      type: "session.snapshot",
      subId,
      nodeId: "node-local",
      sessionId: "sess-1",
      nodeEpoch: "epoch-1",
      seq: 1,
      state: {
        session: makeSession({ id: "sess-1", status: "waiting_input" }),
        streams: [makeRootStream({ sessionId: "sess-1" })],
        events: [],
        queue: [],
        dialogs: [q1, q2],
        projects: [],
        sandboxRestartRequired: false,
      },
    });

    const layout = new LayoutStore({ viewportWidth: 320, storage: null });
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();

      // Verify arrow buttons on 320px / touch have >= 44x44 non-shrinking hit targets
      const prevBtn = host.querySelector<HTMLButtonElement>(
        'button[aria-label="Предыдущий вопрос"]',
      )!;
      const nextBtn = host.querySelector<HTMLButtonElement>(
        'button[aria-label="Следующий вопрос"]',
      )!;
      expect(prevBtn.className).toContain("min-h-[44px]");
      expect(prevBtn.className).toContain("min-w-[44px]");
      expect(prevBtn.className).toContain("shrink-0");
      expect(nextBtn.className).toContain("min-h-[44px]");
      expect(nextBtn.className).toContain("min-w-[44px]");
      expect(nextBtn.className).toContain("shrink-0");

      // Answer q-1: HTTP 200 resolves immediately while ALL WS frames are delayed
      host
        .querySelector<HTMLButtonElement>('button[data-question-option="staging"]')!
        .click();
      await flushAll();

      // q-1 must NOT reactivate; dock must show q-2 only (no series counter)
      expect(respondDialog).toHaveBeenCalledTimes(1);
      expect(
        host.querySelector<HTMLElement>('[data-testid="question-dock"]')?.dataset.dialogId,
      ).toBe("q-2");
      expect(host.querySelector('[data-testid="question-series-counter"]')).toBeNull();
      expect(stores.dialogs.getOperation("node-local", "sess-1", "q-1")?.kind).toBe(
        "accepted",
      );

      // Answer q-2: HTTP 200 resolves while WS frames are STILL delayed
      now += 600;
      host
        .querySelector<HTMLButtonElement>('button[data-question-option="eu-west"]')!
        .click();
      await flushAll();

      expect(respondDialog).toHaveBeenCalledTimes(2);
      // Neither q-1 nor q-2 reactivates
      expect(host.querySelector('[data-testid="question-dock"]')).toBeNull();
      expect(stores.dialogs.getOperation("node-local", "sess-1", "q-1")?.kind).toBe(
        "accepted",
      );
      expect(stores.dialogs.getOperation("node-local", "sess-1", "q-2")?.kind).toBe(
        "accepted",
      );

      // Delayed WS frames finally arrive -> temporary accepted state is evicted without unconfirmed notice
      const cmd1 = respondDialog.mock.calls[0][3];
      const cmd2 = respondDialog.mock.calls[1][3];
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
            createdAt: "2026-12-07T00:00:02Z",
            payload: {
              kind: "dialog",
              dialog: {
                ...q1,
                state: "answered",
                answerJson: { answers: { target: { answers: ["staging"] } } },
              },
              commandId: cmd1,
            },
          },
          {
            seq: 3,
            sessionId: "sess-1",
            streamId: "stream-root",
            createdAt: "2026-12-07T00:00:03Z",
            payload: {
              kind: "dialog",
              dialog: {
                ...q2,
                state: "answered",
                answerJson: { answers: { region: { answers: ["eu-west"] } } },
              },
              commandId: cmd2,
            },
          },
        ],
      });
      await flushAll();

      expect(stores.dialogs.getOperation("node-local", "sess-1", "q-1")).toBeNull();
      expect(stores.dialogs.getOperation("node-local", "sess-1", "q-2")).toBeNull();
      expect(host.querySelector('[data-testid="question-dock"]')).toBeNull();
      expect(host.querySelector('[data-testid="question-closed-notice"]')).toBeNull();
      expect(host.querySelector('[data-testid="question-owner-uncertain"]')).toBeNull();
    } finally {
      unmount(component);
    }
  });

  it("handles reverse order when WS confirmations arrive before HTTP receipts", async () => {
    const resolvers: Array<(res: Schemas["RespondDialogResponse"]) => void> = [];
    const respondDialog = vi.fn<ZavodApi["respondDialog"]>(
      () =>
        new Promise((res) => {
          resolvers.push(res);
        }),
    );

    let now = 30_000;
    vi.spyOn(Date, "now").mockImplementation(() => now);

    const stores = createTestStores({ respondDialog });
    const subId = stores.session.open("node-local", "sess-1");
    const q1 = makeQuestionDialog({ requestId: "q-1" });
    const q2 = makeQuestionDialog({
      requestId: "q-2",
      payloadJson: {
        questions: [
          {
            id: "region",
            question: "Выберите регион",
            options: [{ label: "eu-west" }],
            isOther: false,
          },
        ],
      },
    });
    stores.session.handleFrame({
      type: "session.snapshot",
      subId,
      nodeId: "node-local",
      sessionId: "sess-1",
      nodeEpoch: "epoch-1",
      seq: 1,
      state: {
        session: makeSession({ id: "sess-1", status: "waiting_input" }),
        streams: [makeRootStream({ sessionId: "sess-1" })],
        events: [],
        queue: [],
        dialogs: [q1, q2],
        projects: [],
        sandboxRestartRequired: false,
      },
    });

    const layout = new LayoutStore({ viewportWidth: 1340, storage: null });
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();

      host
        .querySelector<HTMLButtonElement>('button[data-question-option="staging"]')!
        .click();
      await flushAll();
      now += 600;
      host
        .querySelector<HTMLButtonElement>('button[data-question-option="eu-west"]')!
        .click();
      await flushAll();

      expect(respondDialog).toHaveBeenCalledTimes(2);
      const cmd1 = respondDialog.mock.calls[0][3];
      const cmd2 = respondDialog.mock.calls[1][3];

      // WS frames arrive FIRST while HTTP requests are still in flight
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
            createdAt: "2026-12-07T00:00:02Z",
            payload: {
              kind: "dialog",
              dialog: { ...q1, state: "answered" },
              commandId: cmd1,
            },
          },
          {
            seq: 3,
            sessionId: "sess-1",
            streamId: "stream-root",
            createdAt: "2026-12-07T00:00:03Z",
            payload: {
              kind: "dialog",
              dialog: { ...q2, state: "answered" },
              commandId: cmd2,
            },
          },
        ],
      });
      await flushAll();

      expect(stores.dialogs.getOperation("node-local", "sess-1", "q-1")).toBeNull();
      expect(stores.dialogs.getOperation("node-local", "sess-1", "q-2")).toBeNull();

      // Late HTTP receipts resolve afterwards and must NOT recreate operations or reactivate dock
      resolvers[0]({
        commandId: cmd1,
        requestId: "q-1",
        replayed: false,
        state: "answered",
        deliveryState: "delivered",
      });
      resolvers[1]({
        commandId: cmd2,
        requestId: "q-2",
        replayed: false,
        state: "answered",
        deliveryState: "delivered",
      });
      await flushAll();

      expect(stores.dialogs.getOperation("node-local", "sess-1", "q-1")).toBeNull();
      expect(stores.dialogs.getOperation("node-local", "sess-1", "q-2")).toBeNull();
      expect(host.querySelector('[data-testid="question-dock"]')).toBeNull();
    } finally {
      unmount(component);
    }
  });

  it("isolates manual and raw JSON inputs across nodes with colliding requestId and blocks secret bypass via raw form", async () => {
    const respondDialog = vi.fn<ZavodApi["respondDialog"]>();
    const stores = createTestStores({ respondDialog });
    stores.shell.nodes["node-remote"] = {
      ...stores.shell.nodes["node-local"],
      nodeId: "node-remote",
      name: "remote",
    };

    const rawFallbackA = makeQuestionDialog({
      requestId: "shared-req",
      payloadJson: { prompt: "Raw A", questions: [] },
    });
    const rawFallbackB = makeQuestionDialog({
      requestId: "shared-req",
      payloadJson: { prompt: "Raw B", questions: [] },
    });
    const secretEmptyQuestions = makeQuestionDialog({
      requestId: "secret-raw",
      payloadJson: { prompt: "Secret token", isSecret: true, questions: [] },
    });

    const subA = stores.session.open("node-local", "sess-1");
    stores.session.handleFrame({
      type: "session.snapshot",
      subId: subA,
      nodeId: "node-local",
      sessionId: "sess-1",
      nodeEpoch: "epoch-a",
      seq: 1,
      state: {
        session: makeSession({ id: "sess-1", status: "waiting_input" }),
        streams: [makeRootStream({ sessionId: "sess-1" })],
        events: [],
        queue: [],
        dialogs: [rawFallbackA],
        projects: [],
        sandboxRestartRequired: false,
      },
    });

    const layout = new LayoutStore({ viewportWidth: 1340, storage: null });
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();

      const rawInputA = host.querySelector<HTMLTextAreaElement>(
        'textarea[aria-label="JSON-ответ"]',
      )!;
      expect(rawInputA).not.toBeNull();
      rawInputA.value = '{"node":"A"}';
      rawInputA.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();

      // Switch to node-remote with identical sessionId and requestId
      const subB = stores.session.open("node-remote", "sess-1");
      stores.session.handleFrame({
        type: "session.snapshot",
        subId: subB,
        nodeId: "node-remote",
        sessionId: "sess-1",
        nodeEpoch: "epoch-b",
        seq: 1,
        state: {
          session: makeSession({ id: "sess-1", status: "waiting_input" }),
          streams: [makeRootStream({ sessionId: "sess-1" })],
          events: [],
          queue: [],
          dialogs: [rawFallbackB],
          projects: [],
          sandboxRestartRequired: false,
        },
      });
      await flushAll();

      const rawInputB = host.querySelector<HTMLTextAreaElement>(
        'textarea[aria-label="JSON-ответ"]',
      )!;
      expect(rawInputB.value).not.toContain('"node":"A"');

      // Secret question even with empty questions array cannot bypass blocking via raw JSON form
      stores.session.dialogs = [secretEmptyQuestions];
      await flushAll();
      expect(host.querySelector('[data-secret-blocked="true"]')).not.toBeNull();
      expect(host.querySelector('textarea[aria-label="JSON-ответ"]')).toBeNull();
      expect(host.querySelector('[data-testid="question-submit-btn"]')).toBeNull();
      expect(respondDialog).not.toHaveBeenCalled();
    } finally {
      unmount(component);
    }
  });
});
