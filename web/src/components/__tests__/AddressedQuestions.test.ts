import { mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import App from "../../App.svelte";
import type { Dialog, Schemas, StreamEvent } from "../../gen/client.js";
import { ApiError, type ZavodApi } from "../../lib/api.js";
import { sessionAddressKey } from "../../lib/sessionList.js";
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

      // Keep the physical editor mounted but unavailable while answering.
      const composerTextarea = host.querySelector<HTMLTextAreaElement>(
        'textarea[aria-label="Message to agent"]',
      )!;
      expect(composerTextarea.closest("[hidden]")).not.toBeNull();

      // Single question: NO series counter, description visible without hover
      const dock = host.querySelector<HTMLElement>('[data-testid="question-dock"]')!;
      expect(dock).not.toBeNull();
      expect(host.querySelector('[data-testid="question-series-counter"]')).toBeNull();
      expect(dock.textContent).toContain("Предрелизный стенд");

      // Collapse and return without losing the message draft.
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
        host.querySelector('[data-testid="question-series-counter"]')?.textContent?.trim(),
      ).toBe("1 из 2");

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

      // Step 1 of 2: renders one question per card
      expect(
        host.querySelector('[data-testid="question-series-counter"]')?.textContent?.trim(),
      ).toBe("1 из 2");
      const field1 = findTextareaByLabel(host, "Какие сценарии важны?");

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
      expect(dialogsRegion.className).toContain("max-h-[min(72dvh,calc(100%-140px))]");

      // Phone touch target on «Позже» is at least 44px
      const deferBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="question-defer-btn"]',
      )!;
      expect(deferBtn.className).toContain("min-h-[44px]");

      // Advancing from step 1 moves to step 2 without calling API yet; submitting step 2 empty fails validation
      field1.value = "Оплата";
      field1.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      const nextStepBtn = host.querySelector<HTMLButtonElement>('[data-testid="question-submit-btn"]')!;
      expect(nextStepBtn.textContent?.trim()).toBe("Далее");
      nextStepBtn.click();
      await flushAll();
      expect(respondDialog).not.toHaveBeenCalled();
      expect(
        host.querySelector('[data-testid="question-series-counter"]')?.textContent?.trim(),
      ).toBe("2 из 2");

      const field2 = findTextareaByLabel(host, "Где проверить?");
      const submitBtn = host.querySelector<HTMLButtonElement>('[data-testid="question-submit-btn"]')!;
      expect(submitBtn.textContent?.trim()).toBe("Ответить");
      submitBtn.click();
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
        mode: "queue",
        accepted: true,
        replayed: true,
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

      // History shows neutral series summary without transport-ack badge and redacts secret
      const historyCard = host.querySelector('[data-testid="dialog-history-card"]');
      expect(
        historyCard?.querySelector('[data-testid="dialog-series-summary"]')?.textContent,
      ).toContain("Ответы на вопросы · 2 из 2");
      expect(historyCard?.textContent).not.toContain("Записано в процесс");
      expect(historyCard?.textContent).not.toContain("Подтверждено исполнителем");
      expect(historyCard?.textContent).not.toContain("Ответ передан");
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
      // Unconfirmed turn in waiting_input explains why steer is unavailable and explicitly offers queue
      expect(clarifySendBtn().textContent).toContain("Уточнение в очередь");
      const queueReason = uncertainNotice.querySelector(
        '[data-testid="question-clarification-target"]',
      );
      expect(queueReason?.textContent).not.toContain("Доступна явная постановка в очередь");
      clarifySendBtn().click();
      await flushAll();
      expect(submitInput).toHaveBeenCalledTimes(1);
      const clarifyKey = submitInput.mock.calls[0][2];
      expect(submitInput.mock.calls[0][3]).toMatchObject({
        mode: "queue",
        text: exactClarification,
      });

      // On 502 drop, retry button labels the previous text, blocks stale click if pending commandId changes, and replays exact key & body
      const clarifyRetryBtn = uncertainNotice.querySelector<HTMLButtonElement>(
        '[data-testid="question-clarification-retry-btn"]',
      )!;
      expect(clarifyRetryBtn).not.toBeNull();
      expect(clarifyRetryBtn.textContent).toContain("прежний текст");
      const draftKey = sessionAddressKey("node-local", "sess-1");
      const origDraft = stores.composer.sessionDrafts[draftKey];
      clarifyRetryBtn.dispatchEvent(new MouseEvent("pointerdown", { bubbles: true, button: 0 }));
      stores.composer.sessionDrafts[draftKey] = {
        ...origDraft,
        pendingSubmission: { ...origDraft.pendingSubmission!, commandId: "cmd-switched" },
      };
      await flushAll();
      clarifyRetryBtn.dispatchEvent(new MouseEvent("click", { bubbles: true, detail: 1 }));
      await flushAll();
      expect(submitInput).toHaveBeenCalledTimes(1);

      stores.composer.sessionDrafts[draftKey] = origDraft;
      await flushAll();
      clarifyRetryBtn.click();
      await flushAll();
      expect(submitInput).toHaveBeenCalledTimes(2);
      expect(submitInput.mock.calls[1][2]).toBe(clarifyKey);
      expect(submitInput.mock.calls[1][3]).toEqual(submitInput.mock.calls[0][3]);
      const clarifyStatus = uncertainNotice.querySelector<HTMLElement>(
        '[data-testid="question-clarification-status"]',
      )!;
      expect(clarifyStatus.dataset.outcome).toBe("queued");
      expect(clarifyStatus.textContent).toContain(
        "Предыдущее уточнение поставлено в очередь.",
      );
      expect(clarifyStatus.className).not.toContain("text-status-online");
      expect(clarifyInput.value).toBe(exactClarification);
      expect(clarifySendBtn().disabled).toBe(true);
      expect(
        uncertainNotice.querySelector('[data-testid="question-clarification-duplicate-guard"]'),
      ).not.toBeNull();

      // Editing text clears duplicate guard, keeps the previous-outcome caption, and enables deliberate send
      clarifyInput.value = "Уточнение: staging";
      clarifyInput.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      expect(
        uncertainNotice.querySelector('[data-testid="question-clarification-status"]')
          ?.textContent,
      ).toContain("Предыдущее уточнение поставлено в очередь.");
      expect(
        uncertainNotice.querySelector('[data-testid="question-clarification-duplicate-guard"]'),
      ).toBeNull();
      expect(clarifySendBtn().disabled).toBe(false);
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
        [qUncertain, permDialog],
        historyEvents,
      );
      await flushAll();
      expect(host.querySelector('[data-testid="question-owner-uncertain"]')).toBeNull();

      // Existing permissions dialog opens as the sole first permission and requires confirmation before sending
      const denyBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="permission-option-permissions_deny"]',
      )!;
      expect(denyBtn).not.toBeNull();
      expect(denyBtn.textContent?.trim()).toBe("Отклонить");
      denyBtn.click();
      await flushAll();
      expect(respondDialog).toHaveBeenCalledTimes(2);
      expect(host.querySelector('[data-testid="permission-confirm-step"]')).not.toBeNull();
      host
        .querySelector<HTMLButtonElement>('[data-testid="permission-confirm-submit-btn"]')!
        .click();
      await flushAll();
      expect(respondDialog).toHaveBeenCalledTimes(3);
      expect(respondDialog.mock.calls[2][2]).toBe("perm-1");
      expect(respondDialog.mock.calls[2][4]).toEqual({ permissions: {}, scope: "turn" });

      // Secret question blocks plaintext input
      stores.session.dialogs = [qSecret];
      await flushAll();
      const restore = host.querySelector<HTMLButtonElement>('[data-testid="question-restore-btn"]');
      expect(restore?.textContent).toContain("защищённый ввод");
      restore!.click();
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

  it("isolates answers across nodes with colliding requestId and shows no raw fallback for malformed or secret requests", async () => {
    const respondDialog = vi.fn<ZavodApi["respondDialog"]>();
    const stores = createTestStores({ respondDialog });
    stores.shell.nodes["node-remote"] = {
      ...stores.shell.nodes["node-local"],
      nodeId: "node-remote",
      name: "remote",
    };

    const questionA = makeQuestionDialog({
      requestId: "shared-req",
      payloadJson: { questions: [{ id: "note", question: "Примечание" }] },
    });
    const questionB = makeQuestionDialog({
      requestId: "shared-req",
      payloadJson: { questions: [{ id: "note", question: "Примечание" }] },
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
        dialogs: [questionA],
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

      const inputA = findTextareaByLabel(host, "Примечание");
      inputA.value = "Node A";
      inputA.dispatchEvent(new Event("input", { bubbles: true }));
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
          dialogs: [questionB],
          projects: [],
          sandboxRestartRequired: false,
        },
      });
      await flushAll();

      expect(findTextareaByLabel(host, "Примечание").value).toBe("");
      stores.session.dialogs = [makeQuestionDialog({ payloadJson: { questions: [] } })];
      await flushAll();
      expect(host.querySelector('[data-testid="question-dock"]')?.textContent).toContain("не передал поля");
      expect(host.querySelector('textarea[aria-label="JSON-ответ"]')).toBeNull();
      expect(host.querySelector('[data-testid="question-submit-btn"]')).toBeNull();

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

  it("wires waiting_input steer target, explicit unlock, shared owner_uncertain recovery, capability queue switch, idle send, and gesture guards through App", async () => {
    const steerSession = vi
      .fn<ZavodApi["steerSession"]>()
      .mockResolvedValueOnce({
        commandId: "steer-ok-1",
        mode: "steer",
        accepted: true,
        replayed: false,
        deliveryState: "delivered",
      })
      .mockResolvedValueOnce({
        commandId: "steer-unc-2",
        mode: "steer",
        accepted: true,
        replayed: false,
        deliveryState: "uncertain",
        deliveryAttemptId: "att-unc-2",
      });
    const submitInput = vi
      .fn<ZavodApi["submitInput"]>()
      .mockResolvedValueOnce({
        commandId: "queue-old-node",
        mode: "queue",
        accepted: true,
        replayed: false,
      })
      .mockResolvedValueOnce({
        commandId: "send-idle-1",
        mode: "send",
        accepted: true,
        replayed: false,
        deliveryState: "delivered",
      });

    const stores = createTestStores({ steerSession, submitInput });
    const qShared = makeQuestionDialog({ requestId: "shared-req", state: "uncertain" });
    const qOther = makeQuestionDialog({ requestId: "other-req", state: "uncertain" });
    const makeTurnStarted = (seq: number, turnId: string): StreamEvent => ({
      seq,
      sessionId: "sess-1",
      streamId: "stream-root",
      turnId,
      createdAt: `2026-12-07T00:00:0${seq}Z`,
      payload: { kind: "turn", status: "started" },
    });
    let eventSeq = 1;

    const subLocal = stores.session.open("node-local", "sess-1");
    stores.session.handleFrame({
      type: "session.snapshot",
      subId: subLocal,
      nodeId: "node-local",
      sessionId: "sess-1",
      nodeEpoch: "epoch-a",
      seq: 1,
      state: {
        session: makeSession({ id: "sess-1", status: "waiting_input" }),
        streams: [makeRootStream({ sessionId: "sess-1" })],
        events: [makeTurnStarted(1, "turn-1")],
        queue: [],
        dialogs: [qShared, qOther],
        projects: [],
        sandboxRestartRequired: false,
      },
    });
    stores.composer.setDraftText("node-local", "sess-1", "Main draft preserved");

    const layout = new LayoutStore({ viewportWidth: 1340, storage: null });
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    const noticeFor = (reqId = "shared-req") =>
      host.querySelector<HTMLElement>(
        `[data-testid="question-owner-uncertain"][data-dialog-id="${reqId}"]`,
      )!;
    const sendBtn = (reqId = "shared-req") =>
      noticeFor(reqId).querySelector<HTMLButtonElement>(
        '[data-testid="question-clarification-send-btn"]',
      )!;
    const statusEl = (reqId = "shared-req") =>
      noticeFor(reqId).querySelector<HTMLElement>(
        '[data-testid="question-clarification-status"]',
      );
    const toggleClarification = (reqId: string) =>
      noticeFor(reqId)
        .querySelector<HTMLButtonElement>('[data-testid="question-clarification-toggle-btn"]')!
        .click();
    const setClarifyText = (value: string, reqId = "shared-req") => {
      const input = noticeFor(reqId).querySelector<HTMLTextAreaElement>(
        '[data-testid="question-clarification-input"]',
      )!;
      input.value = value;
      input.dispatchEvent(new Event("input", { bubbles: true }));
    };
    const pushTurn = (turnId: string) => {
      stores.session.events = [
        ...stores.session.events,
        makeTurnStarted(++eventSeq, turnId),
      ];
    };

    try {
      await flushAll();

      // 1. waiting_input with confirmed turn-1 routes through guarded steer, settles neutrally, and unlocks explicitly
      toggleClarification("shared-req");
      toggleClarification("other-req");
      await flushAll();

      setClarifyText("Уточнение в turn-1");
      await flushAll();
      expect(
        noticeFor().querySelector('[data-testid="question-clarification-target"]'),
      ).toBeNull();
      expect(sendBtn().textContent).toContain("Уточнить текущий ход");
      sendBtn().click();
      await flushAll();

      expect(steerSession).toHaveBeenCalledTimes(1);
      expect(steerSession.mock.calls[0][3]).toEqual({
        expectedTurnId: "turn-1",
        text: "Уточнение в turn-1",
      });
      expect(submitInput).not.toHaveBeenCalled();
      expect(stores.composer.getDraft("node-local", "sess-1").text).toBe(
        "Main draft preserved",
      );
      expect(statusEl("other-req")).toBeNull();
      expect(statusEl()?.getAttribute("role")).toBe("status");
      expect(statusEl()?.dataset.outcome).toBe("accepted");
      expect(statusEl()?.className).not.toContain("text-status-online");
      expect(sendBtn().disabled).toBe(true);

      noticeFor()
        .querySelector<HTMLButtonElement>(
          '[data-testid="question-clarification-prepare-new-btn"]',
        )!
        .click();
      await flushAll();
      expect(sendBtn().disabled).toBe(false);
      expect(
        noticeFor().querySelector('[data-testid="question-clarification-duplicate-guard"]'),
      ).toBeNull();

      // 2. Stale pointerdown / held Space across turn changes and repeat Enter are blocked
      setClarifyText("Для проверки жестов");
      await flushAll();

      const btn = sendBtn();
      btn.dispatchEvent(new MouseEvent("pointerdown", { bubbles: true, button: 0 }));
      pushTurn("turn-2");
      await flushAll();
      btn.dispatchEvent(new MouseEvent("click", { bubbles: true, detail: 1 }));
      await flushAll();
      expect(steerSession).toHaveBeenCalledTimes(1);

      btn.dispatchEvent(
        new KeyboardEvent("keydown", { key: " ", bubbles: true, cancelable: true }),
      );
      pushTurn("turn-3");
      await flushAll();
      window.dispatchEvent(new KeyboardEvent("keyup", { key: " ", bubbles: true }));
      btn.dispatchEvent(new MouseEvent("click", { bubbles: true, detail: 0 }));
      await flushAll();
      expect(steerSession).toHaveBeenCalledTimes(1);

      const repeatEv = new KeyboardEvent("keydown", {
        key: "Enter",
        repeat: true,
        bubbles: true,
        cancelable: true,
      });
      btn.dispatchEvent(repeatEv);
      expect(repeatEv.defaultPrevented).toBe(true);

      // 3. Fresh click sends to turn-3; owner_uncertain alerts inline and routes recovery only to shared composer alert
      sendBtn().click();
      await flushAll();
      expect(steerSession).toHaveBeenCalledTimes(2);
      expect(steerSession.mock.calls[1][3]).toEqual({
        expectedTurnId: "turn-3",
        text: "Для проверки жестов",
      });
      expect(statusEl()?.getAttribute("role")).toBe("alert");
      expect(statusEl()?.dataset.outcome).toBe("owner_uncertain");
      expect(
        noticeFor().querySelector('[data-testid="question-clarification-retry-btn"]'),
      ).toBeNull();
      expect(
        noticeFor().querySelector('[data-testid="question-clarification-reconcile-btn"]'),
      ).toBeNull();
      expect(
        noticeFor().querySelector('[data-testid="question-clarification-discard-btn"]'),
      ).toBeNull();

      const sharedAlert = host.querySelector<HTMLElement>(
        '[data-testid="session-submission-alert"]',
      )!;
      expect(
        sharedAlert.querySelector('[data-testid="pending-input-reconcile-btn"]'),
      ).not.toBeNull();
      Array.from(sharedAlert.querySelectorAll("button"))
        .find((b) => b.textContent?.trim() === "Скрыть")!
        .click();
      await flushAll();

      // 4. Harness without supportsSteer switches target to explicit queue and still guards turn changes
      stores.shell.nodes["node-local"] = {
        ...stores.shell.nodes["node-local"],
        capabilities: stores.shell.nodes["node-local"].capabilities.map((cap) => ({
          ...cap,
          supportsSteer: false,
        })),
      };
      stores.session.session = makeSession({ id: "sess-1", status: "running" });
      await flushAll();
      expect(
        noticeFor().querySelector<HTMLElement>(
          '[data-testid="question-clarification-target"]',
        )?.dataset.clarificationMode,
      ).toBe("queue");
      expect(sendBtn().textContent).toContain("Уточнение в очередь");

      const queueBtn = sendBtn();
      queueBtn.dispatchEvent(new MouseEvent("pointerdown", { bubbles: true, button: 0 }));
      pushTurn("turn-4");
      await flushAll();
      queueBtn.dispatchEvent(new MouseEvent("click", { bubbles: true, detail: 1 }));
      await flushAll();
      expect(submitInput).not.toHaveBeenCalled();

      sendBtn().click();
      await flushAll();
      expect(submitInput).toHaveBeenNthCalledWith(
        1,
        "node-local",
        "sess-1",
        expect.any(String),
        { mode: "queue", text: "Для проверки жестов" },
      );

      // 5. Transition to idle switches target to a normal new turn with honest label and send payload
      stores.session.session = makeSession({ id: "sess-1", status: "idle" });
      setClarifyText("Новый ход после idle");
      await flushAll();
      expect(
        noticeFor().querySelector('[data-testid="question-clarification-target"]'),
      ).toBeNull();
      expect(sendBtn().textContent).toContain("Отправить новым ходом");
      sendBtn().click();
      await flushAll();
      expect(submitInput).toHaveBeenNthCalledWith(
        2,
        "node-local",
        "sess-1",
        expect.any(String),
        { mode: "send", text: "Новый ход после idle" },
      );
      expect(statusEl()?.getAttribute("role")).toBe("status");
      expect(statusEl()?.dataset.outcome).toBe("accepted");
      expect(statusEl()?.className).not.toContain("text-status-online");
    } finally {
      unmount(component);
    }
  });

  it("routes Antigravity ask_question mcp_elicitation into 1-question-per-card QuestionDock, supports 2-click submit and cancel, renders feed history, and keeps third-party MCP select bounded", async () => {
    const respondDialog = vi
      .fn<ZavodApi["respondDialog"]>()
      .mockImplementation(async (_nodeId, _sessionId, requestId, commandId) => ({
        commandId,
        requestId,
        replayed: false,
        state: "answered",
        deliveryState: "delivered",
      }));

    let now = 50_000;
    vi.spyOn(Date, "now").mockImplementation(() => now);

    const stores = createTestStores({ respondDialog });
    const agyAskDialog: Dialog = {
      requestId: "agy-ask-1",
      sessionId: "sess-1",
      streamId: "stream-root",
      kind: "mcp_elicitation",
      schemaJson: { type: "object", required: ["action"] },
      payloadJson: {
        message: "The agent has 2 questions.",
        mode: "form",
        serverName: "Antigravity",
        requestedSchema: {
          type: "object",
          properties: {
            q1: {
              type: "string",
              title: "Есть ли тикет для этой задачи?",
              oneOf: [
                { const: "1", title: "(Recommended) Ticketless" },
                { const: "2", title: "Указать тикет вручную" },
              ],
            },
            q1_other: {
              type: "string",
              title: "Other",
              description: "Optional free-form answer",
            },
            q2: {
              type: "string",
              title: "Какой подход выбрать?",
              oneOf: [
                { const: "1", title: "Минимальный фикс" },
                { const: "2", title: "Полный рефакторинг" },
              ],
            },
            q2_other: {
              type: "string",
              title: "Other",
            },
          },
        },
      },
      state: "pending",
      createdAt: "2026-12-07T00:00:00Z",
    };
    const agyCancelDialog: Dialog = {
      ...agyAskDialog,
      requestId: "agy-ask-cancel",
    };
    const thirdPartyMcp: Dialog = {
      requestId: "mcp-ext-1",
      sessionId: "sess-1",
      streamId: "stream-root",
      kind: "mcp_elicitation",
      schemaJson: { type: "object", required: ["action"] },
      payloadJson: {
        message: "Pick a project",
        mode: "form",
        serverName: "tracker",
        requestedSchema: {
          type: "object",
          properties: {
            project: {
              type: "string",
              title: "Project",
              oneOf: [{ const: "p1", title: "Very long external tracker project label" }],
            },
          },
        },
      },
      state: "pending",
      createdAt: "2026-12-07T00:00:01Z",
    };

    const subId = stores.session.open("node-local", "sess-1");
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
        events: [
          {
            seq: 1,
            sessionId: "sess-1",
            streamId: "stream-root",
            turnId: "turn-agy",
            createdAt: "2026-12-07T00:00:00Z",
            payload: { kind: "message", role: "user", text: "Help me" },
          },
        ],
        queue: [],
        dialogs: [agyAskDialog, thirdPartyMcp],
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

      // Antigravity ask_question routes into QuestionDock, while third-party MCP stays in Запросы MCP (1) with bounded <select>
      expect(host.textContent).toContain("Запросы MCP (1)");
      const mcpSelect = host.querySelector<HTMLSelectElement>('select[name="project"]')!;
      expect(mcpSelect).not.toBeNull();
      expect(mcpSelect.className).toContain("w-full");
      expect(mcpSelect.className).toContain("max-w-full");
      expect(mcpSelect.className).toContain("min-w-0");

      const dock = host.querySelector<HTMLElement>('[data-testid="question-dock"]')!;
      expect(dock.dataset.dialogId).toBe("agy-ask-1");
      expect(dock.querySelector('[data-testid="question-series-counter"]')?.textContent?.trim()).toBe(
        "1 из 2",
      );
      expect(dock.querySelector('[role="group"]')?.getAttribute("aria-label")).toBe(
        "Есть ли тикет для этой задачи?",
      );
      expect(dock.querySelector('button[data-question-option="Минимальный фикс"]')).toBeNull();

      // Click option 1 on Q1 -> immediately advances to Q2 without submitting yet
      dock
        .querySelector<HTMLButtonElement>('button[data-question-option="(Recommended) Ticketless"]')!
        .click();
      await flushAll();
      expect(respondDialog).not.toHaveBeenCalled();
      expect(dock.querySelector('[data-testid="question-series-counter"]')?.textContent?.trim()).toBe(
        "2 из 2",
      );
      expect(dock.textContent).toContain("Какой подход выбрать?");

      // Navigate back to Q1 -> chosen option is highlighted
      dock.querySelector<HTMLButtonElement>('[data-testid="question-step-prev"]')!.click();
      await flushAll();
      const q1SelectedBtn = dock.querySelector<HTMLButtonElement>(
        'button[data-question-option="(Recommended) Ticketless"]',
      )!;
      expect(q1SelectedBtn.getAttribute("aria-pressed")).toBe("true");

      // Navigate forward to Q2 and click option 2 -> submits { action: "accept", content: { q1: "1", q2: "2" } } immediately!
      dock.querySelector<HTMLButtonElement>('[data-testid="question-step-next"]')!.click();
      await flushAll();
      now += 600;
      dock
        .querySelector<HTMLButtonElement>('button[data-question-option="Полный рефакторинг"]')!
        .click();
      await flushAll();

      expect(respondDialog).toHaveBeenCalledTimes(1);
      expect(respondDialog.mock.calls[0][2]).toBe("agy-ask-1");
      expect(respondDialog.mock.calls[0][4]).toEqual({
        action: "accept",
        content: { q1: "1", q2: "2" },
      });

      // Answered ask_question event renders in feed as DialogHistoryCard with human-readable labels and no boilerplate message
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
            turnId: "turn-agy",
            createdAt: "2026-12-07T00:00:05Z",
            payload: {
              kind: "dialog",
              dialog: {
                ...agyAskDialog,
                state: "answered",
                answerJson: { action: "accept", content: { q1: "1", q2: "2" } },
              },
              commandId: respondDialog.mock.calls[0][3],
            },
          },
        ],
      });
      await flushAll();

      const historyCard = host.querySelector<HTMLElement>('[data-testid="dialog-history-card"]')!;
      expect(historyCard).not.toBeNull();
      expect(historyCard.textContent).toContain("Есть ли тикет для этой задачи?");
      expect(historyCard.textContent).toContain("(Recommended) Ticketless");
      expect(historyCard.textContent).toContain("Какой подход выбрать?");
      expect(historyCard.textContent).toContain("Полный рефакторинг");
      expect(historyCard.textContent).not.toContain("The agent has 2 questions.");
      expect(historyCard.textContent).not.toContain("Ответы на вопросы");
      expect(historyCard.textContent).not.toContain("Записано в процесс");
      expect(historyCard.querySelectorAll("dl dt")).toHaveLength(2);
      expect(historyCard.querySelectorAll("dl dd")).toHaveLength(2);

      // Cancel button on ask_question submits { action: "cancel" }
      stores.session.dialogs = [agyCancelDialog];
      await flushAll();
      now += 600;
      host.querySelector<HTMLButtonElement>('[data-testid="question-cancel-btn"]')!.click();
      await flushAll();
      expect(respondDialog).toHaveBeenCalledTimes(2);
      expect(respondDialog.mock.calls[1][2]).toBe("agy-ask-cancel");
      expect(respondDialog.mock.calls[1][4]).toEqual({ action: "cancel" });
    } finally {
      unmount(component);
    }
  });

  it("replaces FeedPlanStrip while an active question popup is open, restores it on defer/answer, and supports 1-9 digit shortcuts outside editable fields", async () => {
    const respondDialog = vi
      .fn<ZavodApi["respondDialog"]>()
      .mockResolvedValue({
        commandId: "cmd-digit-1",
        requestId: "q-digit",
        replayed: false,
        state: "answered",
        deliveryState: "delivered",
      });

    const stores = createTestStores({
      respondDialog,
      readSessionFile: async (_, _session, path) => ({
        path, content: "<p>Example</p>", sizeBytes: 14, binary: false, truncated: false,
      }),
    });
    activateSession(
      stores,
      [
        {
          seq: 1,
          sessionId: "sess-1",
          streamId: "stream-root",
          turnId: "turn-preview",
          createdAt: "2026-12-07T00:00:00Z",
          payload: { kind: "message", role: "assistant", text: "![Example](zavod-viz:" + "a".repeat(64) + ")" },
        },
        {
          seq: 2,
          sessionId: "sess-1",
          streamId: "stream-root",
          turnId: "turn-plan",
          createdAt: "2026-12-07T00:00:01Z",
          payload: {
            kind: "plan",
            entries: [
              { stepId: "step-1", text: "Prepare migration", status: "in_progress" },
              { stepId: "step-2", text: "Verify tests", status: "pending" },
            ],
          },
        },
      ],
      { status: "waiting_input" },
    );

    const qDigit = makeQuestionDialog({
      requestId: "q-digit",
      payloadJson: {
        questions: [
          {
            id: "evening",
            question: "Как бы ты провёл свободный вечер?",
            options: [
              { label: "Почитал бы книгу" },
              { label: "Посмотрел бы фильм" },
              { label: "Пошёл бы гулять" },
            ],
            isOther: true,
          },
        ],
      },
    });
    stores.session.dialogs = [qDigit];

    const layout = new LayoutStore({ viewportWidth: 1340, storage: null });
    // Enter Zen mode so floating Plan card is hidden and FeedPlanStrip owns plan visibility above composer
    layout.closeRight();
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();

      // The expanded question replaces the plan strip
      expect(host.querySelector('[data-testid="question-dock"]')).not.toBeNull();
      expect(host.querySelector('[data-testid="feed-plan-strip"]')).toBeNull();
      expect(host.querySelectorAll("[data-question-keycap]").length).toBe(3);

      // Folding restores FeedPlanStrip
      host.querySelector<HTMLButtonElement>('[data-testid="question-defer-btn"]')!.click();
      await flushAll();
      expect(host.querySelector('[data-testid="question-dock"]')).toBeNull();
      expect(host.querySelectorAll('[data-testid="feed-plan-strip"]').length).toBe(1);

      // Restoring question hides FeedPlanStrip again
      host.querySelector<HTMLButtonElement>('[data-testid="question-restore-btn"]')!.click();
      await flushAll();
      expect(host.querySelector('[data-testid="question-dock"]')).not.toBeNull();
      expect(host.querySelector('[data-testid="feed-plan-strip"]')).toBeNull();

      // An inline preview in the previous reply must not block question shortcuts.
      expect(host.querySelector('iframe[title="Example"]')).not.toBeNull();
      // Typing a number in the active answer must not trigger a shortcut.
      const answer = host.querySelector<HTMLTextAreaElement>('[data-testid="question-dock"] textarea')!;
      answer.focus();
      answer.dispatchEvent(new KeyboardEvent("keydown", { key: "2", bubbles: true, cancelable: true }));
      await flushAll();
      expect(respondDialog).not.toHaveBeenCalled();

      answer.blur();
      window.dispatchEvent(new KeyboardEvent("keydown", { key: "2", bubbles: true, cancelable: true }));
      await flushAll();
      expect(respondDialog).toHaveBeenCalledTimes(1);
      expect(respondDialog.mock.calls[0][4]).toEqual({
        answers: { evening: { answers: ["Посмотрел бы фильм"] } },
      });

      // Once answered, FeedPlanStrip returns cleanly (and only once)
      stores.session.dialogs = [{ ...qDigit, state: "answered" }];
      await flushAll();
      expect(host.querySelector('[data-testid="question-dock"]')).toBeNull();
      expect(host.querySelectorAll('[data-testid="feed-plan-strip"]').length).toBe(1);
    } finally {
      unmount(component);
    }
  });
});
