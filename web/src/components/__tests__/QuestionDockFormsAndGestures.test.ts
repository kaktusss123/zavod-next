import { mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import App from "../../App.svelte";
import type { Dialog } from "../../gen/client.js";
import { ApiError, type ZavodApi } from "../../lib/api.js";
import type { UserInputQuestion } from "../../lib/dialogs.js";
import type { AppStores } from "../../stores/app.svelte.js";
import { LayoutStore } from "../../stores/layout.svelte.js";
import {
  activateSession,
  createTestStores,
  findTextareaByLabel,
  flushAll,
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
    payloadJson: { questions: [] },
    state: "pending",
    createdAt: "2026-12-07T00:00:00Z",
    ...overrides,
  };
}

function prefillTextForm(
  stores: AppStores,
  requestId: string,
  fields: readonly { id: string; question: string; value: string }[],
): void {
  const questions: UserInputQuestion[] = fields.map(({ id, question }) => ({
    id,
    question,
    options: [],
    isOther: false,
    isSecret: false,
  }));
  for (const field of fields) {
    stores.dialogs.setUserInputDraft(
      "node-local",
      "sess-1",
      requestId,
      questions,
      field.id,
      { otherText: field.value },
    );
  }
}

async function setTextareaValue(el: HTMLTextAreaElement, value: string): Promise<void> {
  el.value = value;
  el.dispatchEvent(new Event("input", { bubbles: true }));
  await flushAll();
}

function pressKey(
  target: EventTarget,
  type: "keydown" | "keyup",
  key: string,
  init: KeyboardEventInit = {},
): KeyboardEvent {
  const ev = new KeyboardEvent(type, { key, bubbles: true, cancelable: true, ...init });
  target.dispatchEvent(ev);
  return ev;
}

function clickAt(
  target: EventTarget,
  opts: { detail: number; clientX?: number; clientY?: number },
): void {
  target.dispatchEvent(
    new MouseEvent("click", { bubbles: true, cancelable: true, ...opts }),
  );
}

function dispatchPointer(
  target: EventTarget,
  type: "pointerdown" | "pointerup",
  opts: { pointerId: number; clientX: number; clientY: number },
): void {
  const init = { bubbles: true, cancelable: true, button: 0, ...opts };
  const ev =
    typeof PointerEvent === "function"
      ? new PointerEvent(type, init)
      : Object.assign(new MouseEvent(type, init), { pointerId: opts.pointerId });
  target.dispatchEvent(ev);
}

describe("QuestionDock forms, gesture guards, JSON mode, and secret blocking", () => {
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

  it("blocks dblclick, touch double-tap, held Enter, stale Space, and stale pointerdown across ready questions while allowing deliberate clicks", async () => {
    const respondDialog = vi
      .fn<ZavodApi["respondDialog"]>()
      .mockImplementation(async (_n, _s, requestId, commandId) => ({
        commandId,
        requestId,
        replayed: false,
        state: "answered",
        deliveryState: "delivered",
      }));

    let now = 40_000;
    vi.spyOn(Date, "now").mockImplementation(() => now);

    const stores = createTestStores({ respondDialog });
    activateSession(stores, [], { status: "waiting_input" });

    const q1Fields = [
      { id: "a", question: "Поле 1A", value: "1A" },
      { id: "b", question: "Поле 1B", value: "1B" },
    ];
    const q2Fields = [
      { id: "c", question: "Поле 2A", value: "2A" },
      { id: "d", question: "Поле 2B", value: "2B" },
    ];
    stores.session.dialogs = [
      makeQuestionDialog({
        requestId: "q-comp-1",
        payloadJson: { questions: q1Fields.map(({ id, question }) => ({ id, question })) },
      }),
      makeQuestionDialog({
        requestId: "q-comp-2",
        payloadJson: { questions: q2Fields.map(({ id, question }) => ({ id, question })) },
      }),
      makeQuestionDialog({
        requestId: "q-quick-3",
        payloadJson: {
          questions: [
            {
              id: "env",
              question: "Выберите окружение",
              options: [{ label: "dev" }, { label: "prod" }],
              isOther: true,
            },
          ],
        },
      }),
      makeQuestionDialog({
        requestId: "q-raw-4",
        payloadJson: { prompt: "Raw fallback question", questions: [] },
      }),
    ];
    prefillTextForm(stores, "q-comp-1", q1Fields);
    prefillTextForm(stores, "q-comp-2", q2Fields);

    const component = mount(App, {
      target: host,
      props: { stores, layout: new LayoutStore({ viewportWidth: 1340, storage: null }), autoStart: false },
    });

    const submitBtn = () =>
      host.querySelector<HTMLButtonElement>('[data-testid="question-submit-btn"]')!;
    const activeId = () =>
      host.querySelector<HTMLElement>('[data-testid="question-dock"]')?.dataset.dialogId;

    try {
      await flushAll();
      expect(activeId()).toBe("q-comp-1");

      // 1. Double-click and touch-style second tap at same coordinates do NOT submit Q2
      clickAt(submitBtn(), { detail: 1, clientX: 120, clientY: 420 });
      await flushAll();
      expect(respondDialog).toHaveBeenCalledTimes(1);
      expect(respondDialog.mock.calls[0][2]).toBe("q-comp-1");
      expect(activeId()).toBe("q-comp-2");

      now += 80;
      clickAt(submitBtn(), { detail: 2, clientX: 120, clientY: 420 });
      now += 80;
      clickAt(submitBtn(), { detail: 1, clientX: 122, clientY: 421 });
      // Late browser detail=2 continuation (484ms after advance) is still blocked on Q2
      now += 324;
      clickAt(submitBtn(), { detail: 2, clientX: 120, clientY: 420 });
      await flushAll();
      expect(respondDialog).toHaveBeenCalledTimes(1);
      expect(activeId()).toBe("q-comp-2");

      // 2. Held Enter submits Q2; repeat Enter + trailing click and late detail=2 do NOT submit Q3
      now += 500;
      submitBtn().focus();
      pressKey(submitBtn(), "keydown", "Enter", { repeat: false });
      clickAt(submitBtn(), { detail: 0 });
      await flushAll();
      expect(respondDialog).toHaveBeenCalledTimes(2);
      expect(activeId()).toBe("q-quick-3");
      expect(
        host.querySelector('textarea[aria-label="Свой ответ: Выберите окружение"]'),
      ).not.toBeNull();

      const q3Opt = host.querySelector<HTMLButtonElement>('button[data-question-option="dev"]')!;
      q3Opt.focus();
      expect(pressKey(q3Opt, "keydown", "Enter", { repeat: true }).defaultPrevented).toBe(true);
      clickAt(q3Opt, { detail: 0 });
      await flushAll();
      expect(respondDialog).toHaveBeenCalledTimes(2);
      pressKey(q3Opt, "keyup", "Enter");

      now += 484;
      clickAt(q3Opt, { detail: 2, clientX: 120, clientY: 420 });
      await flushAll();
      expect(respondDialog).toHaveBeenCalledTimes(2);
      expect(activeId()).toBe("q-quick-3");

      // 3. Space held across question switch -> keyup + click do NOT submit Q4
      pressKey(q3Opt, "keydown", " ", { repeat: false });
      host.querySelector<HTMLButtonElement>('button[aria-label="Следующий вопрос"]')!.click();
      await flushAll();
      expect(activeId()).toBe("q-raw-4");

      const rawBtn = submitBtn();
      rawBtn.focus();
      pressKey(rawBtn, "keydown", " ", { repeat: true });
      pressKey(rawBtn, "keyup", " ");
      clickAt(rawBtn, { detail: 0 });
      await flushAll();
      expect(respondDialog).toHaveBeenCalledTimes(2);

      // 4. pointerdown on Q4, switch back to Q3 before release -> stale pointer click blocked
      dispatchPointer(rawBtn, "pointerdown", { pointerId: 7, clientX: 50, clientY: 50 });
      host.querySelector<HTMLButtonElement>('button[aria-label="Предыдущий вопрос"]')!.click();
      await flushAll();
      expect(activeId()).toBe("q-quick-3");

      const q3OptAgain = host.querySelector<HTMLButtonElement>('button[data-question-option="dev"]')!;
      dispatchPointer(q3OptAgain, "pointerup", { pointerId: 7, clientX: 50, clientY: 50 });
      clickAt(q3OptAgain, { detail: 1, clientX: 50, clientY: 50 });
      await flushAll();
      expect(respondDialog).toHaveBeenCalledTimes(2);

      // 5. Deliberate clicks at different coordinates succeed immediately without global cooldown
      clickAt(q3OptAgain, { detail: 1, clientX: 300, clientY: 500 });
      await flushAll();
      expect(respondDialog).toHaveBeenCalledTimes(3);
      expect(activeId()).toBe("q-raw-4");

      now += 50;
      clickAt(submitBtn(), { detail: 1, clientX: 100, clientY: 600 });
      await flushAll();
      expect(respondDialog).toHaveBeenCalledTimes(4);
      expect(respondDialog.mock.calls[3][2]).toBe("q-raw-4");
    } finally {
      unmount(component);
    }
  });

  it("steps through multi-question single-choice cards, highlights prior selections on back-nav, keeps inline Other text, has no dangling label, and allows Enter/repeat newlines in JSON editor", async () => {
    const respondDialog = vi.fn<ZavodApi["respondDialog"]>().mockResolvedValue({
      commandId: "cmd-radio",
      requestId: "q-radio",
      replayed: false,
      state: "answered",
      deliveryState: "delivered",
    });

    let now = 60_000;
    vi.spyOn(Date, "now").mockImplementation(() => now);

    const stores = createTestStores({ respondDialog });
    activateSession(stores, [], { status: "waiting_input" });
    stores.session.dialogs = [
      makeQuestionDialog({
        requestId: "q-radio",
        payloadJson: {
          questions: [
            {
              id: "target",
              header: "Стенд",
              question: "Куда выкатить?",
              options: [
                { label: "staging", description: "Предрелиз" },
                { label: "prod", description: "Боевой" },
              ],
              isOther: true,
            },
            {
              id: "mode",
              header: "Режим",
              question: "Как запускать?",
              options: [
                { label: "fast", description: "Быстро" },
                { label: "safe", description: "Осторожно" },
              ],
              isOther: false,
            },
          ],
        },
      }),
    ];

    const component = mount(App, {
      target: host,
      props: { stores, layout: new LayoutStore({ viewportWidth: 1340, storage: null }), autoStart: false },
    });

    try {
      await flushAll();

      // No dangling <label for="...">
      for (const label of host.querySelectorAll<HTMLLabelElement>("label[for]")) {
        expect(document.getElementById(label.getAttribute("for")!)).not.toBeNull();
      }

      // Desktop summary touch target >= 24px
      const desktopSummary = host.querySelector<HTMLElement>(
        '[data-testid="question-payload-details"] summary',
      )!;
      expect(desktopSummary.className).toContain("min-h-[24px]");

      // Step 1: clicking option records selection and advances to step 2 without submitting
      const stagingBtn = host.querySelector<HTMLButtonElement>(
        'button[data-question-option="staging"]',
      )!;
      stagingBtn.click();
      await flushAll();
      expect(respondDialog).not.toHaveBeenCalled();
      expect(
        host.querySelector('[data-testid="question-series-counter"]')?.textContent?.trim(),
      ).toBe("2 из 2");
      expect(host.querySelector('button[data-question-option="fast"]')).not.toBeNull();

      // Navigate back to step 1: chosen option is highlighted; focusing Other does NOT clear selection
      host.querySelector<HTMLButtonElement>('[data-testid="question-step-prev"]')!.click();
      await flushAll();
      const stagingBtnBack = host.querySelector<HTMLButtonElement>(
        'button[data-question-option="staging"]',
      )!;
      expect(stagingBtnBack.getAttribute("aria-pressed")).toBe("true");

      const otherTextarea = host.querySelector<HTMLTextAreaElement>(
        'textarea[aria-label="Свой ответ — Стенд: Куда выкатить?"]',
      )!;
      otherTextarea.focus();
      otherTextarea.dispatchEvent(new FocusEvent("focus", { bubbles: true }));
      await flushAll();
      expect(stagingBtnBack.getAttribute("aria-pressed")).toBe("true");

      // Typing custom Other text switches to Other and advances on «Далее»
      await setTextareaValue(otherTextarea, "canary-eu");
      expect(stagingBtnBack.getAttribute("aria-pressed")).toBe("false");
      const nextBtn = host.querySelector<HTMLButtonElement>('[data-testid="question-submit-btn"]')!;
      expect(nextBtn.textContent?.trim()).toBe("Далее");
      now += 600;
      nextBtn.click();
      await flushAll();
      expect(respondDialog).not.toHaveBeenCalled();
      expect(
        host.querySelector('[data-testid="question-series-counter"]')?.textContent?.trim(),
      ).toBe("2 из 2");

      // Switch to JSON mode: Enter and held repeat Enter + IME must NOT be blocked in JSON textarea
      const toggleBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="question-mode-toggle-btn"]',
      )!;
      toggleBtn.click();
      await flushAll();
      const jsonArea = host.querySelector<HTMLTextAreaElement>(
        'textarea[aria-label="JSON-ответ"]',
      )!;
      expect(pressKey(jsonArea, "keydown", "Enter", { repeat: false }).defaultPrevented).toBe(false);
      expect(pressKey(jsonArea, "keydown", "Enter", { repeat: true }).defaultPrevented).toBe(false);
      expect(pressKey(jsonArea, "keydown", "Enter", { isComposing: true }).defaultPrevented).toBe(false);

      // Switch back to Form (still on step 2) and click option -> submits both answers immediately
      toggleBtn.click();
      await flushAll();
      now += 600;
      host.querySelector<HTMLButtonElement>('button[data-question-option="fast"]')!.click();
      await flushAll();
      expect(respondDialog).toHaveBeenCalledTimes(1);
      expect(respondDialog.mock.calls[0][4]).toEqual({
        answers: {
          target: { answers: ["canary-eu"] },
          mode: { answers: ["fast"] },
        },
      });
    } finally {
      unmount(component);
    }
  });

  it("supports payloadJson viewer, independent form/JSON drafts, external-close preservation, and conservative secret blocking", async () => {
    const respondDialog = vi
      .fn<ZavodApi["respondDialog"]>()
      .mockRejectedValueOnce(new ApiError(502, "peer_outcome_uncertain", "Lost response"))
      .mockResolvedValueOnce({
        commandId: "cmd-json-retry",
        requestId: "q-json-1",
        replayed: true,
        state: "answered",
        deliveryState: "delivered",
      });

    const stores = createTestStores({ respondDialog });
    activateSession(stores, [], { status: "waiting_input" });

    const q1 = makeQuestionDialog({
      requestId: "q-json-1",
      payloadJson: {
        customMeta: "exact-payload-marker",
        questions: [
          {
            id: "target",
            header: "Стенд",
            question: "Куда выкатить?",
            options: [{ label: "staging" }, { label: "prod" }],
            isOther: true,
          },
        ],
      },
    });
    const q2 = makeQuestionDialog({
      requestId: "q-json-2",
      payloadJson: {
        questions: [
          { id: "note", header: "Релиз", question: "Комментарий" },
          { id: "owner", question: "Владелец" },
          { id: "ticket", header: "Номер задачи", question: "Номер задачи" },
          {
            id: "channel",
            question: "Какой канал?",
            options: [{ label: "beta" }],
            isOther: true,
          },
        ],
      },
    });
    const qMalformedSecret = makeQuestionDialog({
      requestId: "q-malformed-secret",
      payloadJson: {
        prompt: "Top secret token prompt",
        secretMarker: "MUST_NOT_LEAK_TO_DOM",
        questions: { id: "tok", header: "Стенд", isSecret: true } as unknown,
      },
    });
    const qMixedSecret = makeQuestionDialog({
      requestId: "q-mixed-secret",
      payloadJson: {
        secretMarker: "MIXED_SECRET_PAYLOAD",
        questions: [
          { id: "pub", header: "Стенд", question: "Public field" },
          { id: "priv", header: "Токен", question: "Secret field", is_secret: true },
        ],
      },
    });

    stores.session.dialogs = [q1, q2];

    const component = mount(App, {
      target: host,
      props: { stores, layout: new LayoutStore({ viewportWidth: 320, storage: null }), autoStart: false },
    });

    const toggleBtn = () =>
      host.querySelector<HTMLButtonElement>('[data-testid="question-mode-toggle-btn"]')!;
    const jsonArea = () =>
      host.querySelector<HTMLTextAreaElement>('textarea[aria-label="JSON-ответ"]')!;

    try {
      await flushAll();

      // 1. Collapsed payloadJson viewer with >=44px mobile touch target on summary
      const details = host.querySelector<HTMLDetailsElement>(
        '[data-testid="question-payload-details"]',
      )!;
      expect(details.open).toBe(false);
      expect(details.textContent).toContain("exact-payload-marker");
      expect(details.querySelector("summary")!.className).toContain("min-h-[44px]");

      // 2. Form and JSON drafts stay independent across toggles and question switches
      const quickOtherWithHeader = host.querySelector<HTMLTextAreaElement>(
        'textarea[aria-label="Свой ответ — Стенд: Куда выкатить?"]',
      )!;
      expect(
        host.querySelector(`label[for="${quickOtherWithHeader.id}"]`)?.textContent?.trim(),
      ).toBe("Свой ответ");
      await setTextareaValue(quickOtherWithHeader, "from-form");
      toggleBtn().click();
      await flushAll();
      expect(jsonArea().value).toContain("from-form");

      await setTextareaValue(jsonArea(), '{"answers":{"target":{"answers":["from-json"]}}}');
      toggleBtn().click();
      await flushAll();
      expect(
        host.querySelector<HTMLTextAreaElement>(
          'textarea[aria-label="Свой ответ — Стенд: Куда выкатить?"]',
        )?.value,
      ).toBe("from-form");

      // Fill both form and JSON on Q2, verify accessible names across steps, then externally cancel Q2 -> both preserved for copy
      host.querySelector<HTMLButtonElement>('button[aria-label="Следующий вопрос"]')!.click();
      await flushAll();
      const noteField = findTextareaByLabel(host, "Комментарий");
      expect(noteField.getAttribute("aria-label")).toBeNull();
      expect(host.querySelector('[data-testid="question-dock-body"]')?.textContent).toContain("Релиз");
      await setTextareaValue(noteField, "form-note-q2");
      host.querySelector<HTMLButtonElement>('[data-testid="question-step-next"]')!.click();
      await flushAll();
      const ownerField = findTextareaByLabel(host, "Владелец");
      expect(ownerField.getAttribute("aria-label")).toBeNull();
      host.querySelector<HTMLButtonElement>('[data-testid="question-step-next"]')!.click();
      await flushAll();
      const ticketField = findTextareaByLabel(host, "Номер задачи");
      expect(ticketField.getAttribute("aria-label")).toBeNull();
      host.querySelector<HTMLButtonElement>('[data-testid="question-step-next"]')!.click();
      await flushAll();
      expect(
        host.querySelector('textarea[aria-label="Свой ответ: Какой канал?"]'),
      ).not.toBeNull();
      toggleBtn().click();
      await flushAll();
      expect(jsonArea().value).toContain("form-note-q2");
      await setTextareaValue(jsonArea(), '{"answers":{"note":{"answers":["json-note-q2"]}}}');

      host.querySelector<HTMLButtonElement>('button[aria-label="Предыдущий вопрос"]')!.click();
      await flushAll();
      toggleBtn().click();
      await flushAll();
      expect(jsonArea().value).toBe('{"answers":{"target":{"answers":["from-json"]}}}');

      stores.dialogs.reconcileWithSession(
        "node-local",
        "sess-1",
        [q1, { ...q2, state: "cancelled" }],
        [],
      );
      stores.session.dialogs = [q1, { ...q2, state: "cancelled" }];
      await flushAll();
      const unaccepted = host.querySelector<HTMLElement>(
        '[data-testid="question-unaccepted-text"]',
      )!;
      expect(unaccepted.textContent).toContain("form-note-q2");
      expect(unaccepted.textContent).toContain("json-note-q2");

      // Invalid JSON fails inline; valid JSON retries with exact same commandId after 502
      await setTextareaValue(jsonArea(), "{broken");
      host.querySelector<HTMLButtonElement>('[data-testid="question-submit-btn"]')!.click();
      await flushAll();
      expect(respondDialog).not.toHaveBeenCalled();
      expect(host.querySelector('[data-testid="question-inline-error"]')).not.toBeNull();

      await setTextareaValue(jsonArea(), '{"answers":{"target":{"answers":["from-json"]}}}');
      host.querySelector<HTMLButtonElement>('[data-testid="question-submit-btn"]')!.click();
      await flushAll();
      expect(respondDialog).toHaveBeenCalledTimes(1);
      const firstKey = respondDialog.mock.calls[0][3];

      host
        .querySelector<HTMLButtonElement>('[data-testid="question-retry-same-key-btn"]')!
        .click();
      await flushAll();
      expect(respondDialog).toHaveBeenCalledTimes(2);
      expect(respondDialog.mock.calls[1][3]).toBe(firstKey);
      expect(respondDialog.mock.calls[1][4]).toEqual({
        answers: { target: { answers: ["from-json"] } },
      });

      // 3. Secret dialogs (isSecret / is_secret) never leak payloadJson or render inputs inside dock
      for (const [dialog, marker] of [
        [qMalformedSecret, "MUST_NOT_LEAK_TO_DOM"],
        [qMixedSecret, "MIXED_SECRET_PAYLOAD"],
      ] as const) {
        stores.session.dialogs = [dialog];
        await flushAll();
        const dock = host.querySelector<HTMLElement>('[data-testid="question-dock"]')!;
        expect(dock.querySelector('[data-secret-blocked="true"]')).not.toBeNull();
        expect(dock.querySelector('[data-testid="question-payload-details"]')).toBeNull();
        expect(dock.querySelector('[data-testid="question-mode-toggle-btn"]')).toBeNull();
        expect(dock.querySelector("textarea")).toBeNull();
        expect(dock.querySelector("input")).toBeNull();
        expect(dock.querySelector('[data-testid="question-submit-btn"]')).toBeNull();
        expect(host.innerHTML).not.toContain(marker);
      }
    } finally {
      unmount(component);
    }
  });

  it("places payload disclosure below submit button on 320px, preserves both form and JSON on conflict, and never silently sends typed custom text on quick option click", async () => {
    const respondDialog = vi
      .fn<ZavodApi["respondDialog"]>()
      .mockRejectedValueOnce(new ApiError(409, "conflict", "Dialog already answered"))
      .mockRejectedValueOnce(new ApiError(409, "conflict", "Dialog already answered"));

    const stores = createTestStores({ respondDialog });
    activateSession(stores, [], { status: "waiting_input" });

    const qCompound = makeQuestionDialog({
      requestId: "q-layout-conflict",
      payloadJson: {
        prompt: "Проверьте детали",
        questions: [
          { id: "scenarios", question: "Какие сценарии важны?" },
          { id: "where", question: "Где проверить?" },
        ],
      },
    });
    const qQuick = makeQuestionDialog({
      requestId: "q-quick-conflict",
      payloadJson: {
        questions: [
          {
            id: "env",
            header: "Стенд",
            question: "Куда выкатить?",
            options: [{ label: "staging" }, { label: "prod" }],
            isOther: true,
          },
        ],
      },
    });
    stores.session.dialogs = [qCompound, qQuick];

    const component = mount(App, {
      target: host,
      props: { stores, layout: new LayoutStore({ viewportWidth: 320, storage: null }), autoStart: false },
    });

    try {
      await flushAll();

      // 1. Primary submit button precedes payload disclosure in DOM order on 320px while keeping 44px summary target
      const submitBtn = host.querySelector<HTMLButtonElement>('[data-testid="question-submit-btn"]')!;
      const payloadDetails = host.querySelector<HTMLDetailsElement>('[data-testid="question-payload-details"]')!;
      expect(submitBtn.compareDocumentPosition(payloadDetails) & Node.DOCUMENT_POSITION_FOLLOWING).not.toBe(0);
      expect(payloadDetails.querySelector("summary")!.className).toContain("min-h-[44px]");

      // 2. Fill form across steps AND different JSON, submit JSON -> 409 preserves BOTH in question-unaccepted-text
      await setTextareaValue(
        findTextareaByLabel(host, "Какие сценарии важны?"),
        "Оплата и возврат",
      );
      host.querySelector<HTMLButtonElement>('[data-testid="question-step-next"]')!.click();
      await flushAll();
      await setTextareaValue(
        findTextareaByLabel(host, "Где проверить?"),
        "Chromium 320",
      );
      host.querySelector<HTMLButtonElement>('[data-testid="question-mode-toggle-btn"]')!.click();
      await flushAll();
      await setTextareaValue(
        host.querySelector<HTMLTextAreaElement>('textarea[aria-label="JSON-ответ"]')!,
        '{"answers":{"scenarios":{"answers":["JSON-only-value"]},"where":{"answers":["ci"]}}}',
      );
      host.querySelector<HTMLButtonElement>('[data-testid="question-submit-btn"]')!.click();
      await flushAll();

      expect(respondDialog).toHaveBeenCalledTimes(1);
      expect(respondDialog.mock.calls[0][4]).toEqual({
        answers: {
          scenarios: { answers: ["JSON-only-value"] },
          where: { answers: ["ci"] },
        },
      });
      const unaccepted1 = host.querySelector<HTMLElement>(
        '[data-testid="question-closed-notice"][data-dialog-id="q-layout-conflict"] [data-testid="question-unaccepted-text"]',
      )!;
      expect(unaccepted1.textContent).toContain("JSON-only-value");
      expect(unaccepted1.textContent).toContain("Оплата и возврат");
      expect(unaccepted1.textContent).toContain("Chromium 320");

      // 3. On quick-choice question, type custom text then click option -> sends ONLY option, preserves BOTH on 409
      await setTextareaValue(
        host.querySelector<HTMLTextAreaElement>(
          'textarea[aria-label="Свой ответ — Стенд: Куда выкатить?"]',
        )!,
        "typed-custom-not-sent",
      );
      host.querySelector<HTMLButtonElement>('button[data-question-option="staging"]')!.click();
      await flushAll();

      expect(respondDialog).toHaveBeenCalledTimes(2);
      expect(respondDialog.mock.calls[1][4]).toEqual({
        answers: { env: { answers: ["staging"] } },
      });
      const unaccepted2 = host.querySelector<HTMLElement>(
        '[data-testid="question-closed-notice"][data-dialog-id="q-quick-conflict"] [data-testid="question-unaccepted-text"]',
      )!;
      expect(unaccepted2.textContent).toContain("staging");
      expect(unaccepted2.textContent).toContain("typed-custom-not-sent");
    } finally {
      unmount(component);
    }
  });

  it("clears Enter/Space gestures on window keyup, window blur, and Space expiry so later accessible click(detail=0) is never permanently blocked", async () => {
    const respondDialog = vi
      .fn<ZavodApi["respondDialog"]>()
      .mockImplementation(async (_n, _s, requestId, commandId) => ({
        commandId,
        requestId,
        replayed: false,
        state: "answered",
        deliveryState: "delivered",
      }));

    let now = 80_000;
    vi.spyOn(Date, "now").mockImplementation(() => now);

    const stores = createTestStores({ respondDialog });
    activateSession(stores, [], { status: "waiting_input" });

    const q1Fields = [{ id: "a", question: "Поле 1", value: "Ответ 1" }];
    const q2Fields = [{ id: "b", question: "Поле 2", value: "Ответ 2" }];
    const q3Fields = [{ id: "c", question: "Поле 3", value: "Ответ 3" }];
    const q4Fields = [{ id: "d", question: "Поле 4", value: "Ответ 4" }];
    stores.session.dialogs = [
      makeQuestionDialog({
        requestId: "q-enter-1",
        payloadJson: { questions: q1Fields.map(({ id, question }) => ({ id, question })) },
      }),
      makeQuestionDialog({
        requestId: "q-enter-2",
        payloadJson: { questions: q2Fields.map(({ id, question }) => ({ id, question })) },
      }),
      makeQuestionDialog({
        requestId: "q-blur-3",
        payloadJson: { questions: q3Fields.map(({ id, question }) => ({ id, question })) },
      }),
      makeQuestionDialog({
        requestId: "q-space-4",
        payloadJson: { questions: q4Fields.map(({ id, question }) => ({ id, question })) },
      }),
    ];
    prefillTextForm(stores, "q-enter-1", q1Fields);
    prefillTextForm(stores, "q-enter-2", q2Fields);
    prefillTextForm(stores, "q-blur-3", q3Fields);
    prefillTextForm(stores, "q-space-4", q4Fields);

    const component = mount(App, {
      target: host,
      props: { stores, layout: new LayoutStore({ viewportWidth: 1340, storage: null }), autoStart: false },
    });

    const submitBtn = () =>
      host.querySelector<HTMLButtonElement>('[data-testid="question-submit-btn"]')!;
    const activeId = () =>
      host.querySelector<HTMLElement>('[data-testid="question-dock"]')?.dataset.dialogId;

    try {
      await flushAll();
      expect(activeId()).toBe("q-enter-1");

      // 1. Real Enter on Q1 submit button removes Q1's button; keyup fires on document.body outside dock
      submitBtn().focus();
      pressKey(submitBtn(), "keydown", "Enter", { repeat: false });
      clickAt(submitBtn(), { detail: 0 });
      await flushAll();
      expect(respondDialog).toHaveBeenCalledTimes(1);
      expect(activeId()).toBe("q-enter-2");

      pressKey(document.body, "keyup", "Enter");

      // 1s later, independent accessible activation (native click, detail=0, no pointerdown/keydown) succeeds
      now += 1000;
      submitBtn().focus();
      submitBtn().click();
      await flushAll();
      expect(respondDialog).toHaveBeenCalledTimes(2);
      expect(respondDialog.mock.calls[1][2]).toBe("q-enter-2");
      expect(activeId()).toBe("q-blur-3");

      // 2. Enter held on Q3 then window loses focus without keyup -> accessible click on Q3 still works
      submitBtn().focus();
      pressKey(submitBtn(), "keydown", "Enter", { repeat: false });
      clickAt(submitBtn(), { detail: 0 });
      await flushAll();
      expect(respondDialog).toHaveBeenCalledTimes(3);
      expect(activeId()).toBe("q-space-4");

      window.dispatchEvent(new Event("blur"));
      now += 1000;

      // 3. Space pressed then cancelled by defer/restore; keyup fires outside dock with NO trailing click -> expires
      pressKey(submitBtn(), "keydown", " ", { repeat: false });
      host.querySelector<HTMLButtonElement>('[data-testid="question-defer-btn"]')!.click();
      await flushAll();
      pressKey(document.body, "keyup", " ");
      host.querySelector<HTMLButtonElement>('[data-testid="question-restore-btn"]')!.click();
      await flushAll();

      now += 1000;
      submitBtn().focus();
      submitBtn().click();
      await flushAll();
      expect(respondDialog).toHaveBeenCalledTimes(4);
      expect(respondDialog.mock.calls[3][2]).toBe("q-space-4");
    } finally {
      unmount(component);
    }
  });

  it("handles prototype question IDs in UI and preserves exact whitespace on submit and clipboard copy", async () => {
    const respondDialog = vi
      .fn<ZavodApi["respondDialog"]>()
      .mockImplementationOnce(async (_n, _s, requestId, commandId) => ({
        commandId,
        requestId,
        replayed: false,
        state: "answered",
        deliveryState: "delivered",
      }))
      .mockRejectedValueOnce(new ApiError(409, "conflict", "Dialog already answered"));

    const prevClipboard = Object.getOwnPropertyDescriptor(navigator, "clipboard");
    const writeText = vi.fn(async (_text: string) => {});
    Object.defineProperty(navigator, "clipboard", { value: { writeText }, configurable: true });

    const stores = createTestStores({ respondDialog });
    activateSession(stores, [], { status: "waiting_input" });
    stores.session.dialogs = [
      makeQuestionDialog({
        requestId: "q-proto-ui",
        payloadJson: {
          questions: [
            { id: "constructor", header: "Ctor", question: "Поле constructor" },
            { id: "__proto__", header: "Proto", question: "Поле proto" },
            { id: "toString", header: "Str", question: "Поле toString" },
          ],
        },
      }),
      makeQuestionDialog({
        requestId: "q-custom-ws",
        payloadJson: {
          questions: [
            { id: "env", header: "Стенд", question: "Куда выкатить?", options: [{ label: "staging" }], isOther: true },
          ],
        },
      }),
    ];

    const component = mount(App, {
      target: host,
      props: { stores, layout: new LayoutStore({ viewportWidth: 1340, storage: null }), autoStart: false },
    });

    try {
      await flushAll();

      const ctorField = findTextareaByLabel(host, "Поле constructor");
      expect(ctorField.value).toBe("");
      await setTextareaValue(ctorField, "  ctor-val  \n");
      host.querySelector<HTMLButtonElement>('[data-testid="question-step-next"]')!.click();
      await flushAll();
      const protoField = findTextareaByLabel(host, "Поле proto");
      expect(protoField.value).toBe("");
      await setTextareaValue(protoField, "  proto-val\n  ");
      host.querySelector<HTMLButtonElement>('[data-testid="question-step-next"]')!.click();
      await flushAll();
      const strField = findTextareaByLabel(host, "Поле toString");
      expect(strField.value).toBe("");
      await setTextareaValue(strField, "\tstr-val ");

      const toggleBtn = () => host.querySelector<HTMLButtonElement>('[data-testid="question-mode-toggle-btn"]')!;
      toggleBtn().click();
      await flushAll();
      expect(host.querySelector<HTMLTextAreaElement>('textarea[aria-label="JSON-ответ"]')!.value).toContain('"__proto__"');

      toggleBtn().click();
      await flushAll();
      host.querySelector<HTMLButtonElement>('[data-testid="question-submit-btn"]')!.click();
      await flushAll();

      const submittedAnswers = (
        respondDialog.mock.calls[0][4] as { answers: Record<string, { answers: string[] }> }
      ).answers;
      expect(Object.getPrototypeOf(submittedAnswers)).toBe(Object.prototype);
      expect(Object.hasOwn(submittedAnswers, "__proto__")).toBe(true);
      expect(submittedAnswers["constructor"]).toEqual({ answers: ["  ctor-val  \n"] });
      expect(submittedAnswers["__proto__"]).toEqual({ answers: ["  proto-val\n  "] });
      expect(submittedAnswers["toString"]).toEqual({ answers: ["\tstr-val "] });

      const exactCustom = "  custom line 1\n    custom line 2  \n";
      await setTextareaValue(
        host.querySelector<HTMLTextAreaElement>('textarea[aria-label="Свой ответ — Стенд: Куда выкатить?"]')!,
        exactCustom,
      );
      host.querySelector<HTMLButtonElement>('[data-testid="question-submit-btn"]')!.click();
      await flushAll();

      expect(respondDialog.mock.calls[1][4]).toEqual({ answers: { env: { answers: [exactCustom] } } });
      const notice = host.querySelector<HTMLElement>(
        '[data-testid="question-closed-notice"][data-dialog-id="q-custom-ws"]',
      )!;
      expect(notice.querySelector('[data-testid="question-unaccepted-text"]')?.textContent).toBe(exactCustom);
      notice.querySelector<HTMLButtonElement>('[data-testid="question-copy-unaccepted-btn"]')!.click();
      await flushAll();
      expect(writeText).toHaveBeenCalledWith(exactCustom);
    } finally {
      unmount(component);
      if (prevClipboard) {
        Object.defineProperty(navigator, "clipboard", prevClipboard);
      } else {
        delete (navigator as { clipboard?: unknown }).clipboard;
      }
    }
  });

  it("reveals next question start and restores safe dock focus on keyboard submit while keeping repeat guards", async () => {
    const respondDialog = vi.fn<ZavodApi["respondDialog"]>().mockImplementation(
      async (_n, _s, requestId, commandId) => ({
        commandId, requestId, replayed: false, state: "answered", deliveryState: "delivered",
      }),
    );
    let now = 90_000;
    vi.spyOn(Date, "now").mockImplementation(() => now);

    const stores = createTestStores({ respondDialog });
    activateSession(stores, [], { status: "waiting_input" });
    const specs = [
      { id: "q-long-1", fields: [{ id: "f1", question: "Поле 1A", value: "1A" }, { id: "f2", question: "Поле 1B", value: "1B" }] },
      { id: "q-long-2", fields: [{ id: "g1", question: "Поле 2A", value: "2A" }, { id: "g2", question: "Поле 2B", value: "2B" }] },
      { id: "q-long-3", fields: [{ id: "h1", question: "Поле 3A", value: "3A" }] },
    ];
    stores.session.dialogs = specs.map(({ id, fields }) =>
      makeQuestionDialog({ requestId: id, payloadJson: { questions: fields.map(({ id: qid, question }) => ({ id: qid, question })) } }),
    );
    for (const { id, fields } of specs) prefillTextForm(stores, id, fields);

    const component = mount(App, {
      target: host,
      props: { stores, layout: new LayoutStore({ viewportWidth: 320, storage: null }), autoStart: false },
    });
    const dock = () => host.querySelector<HTMLElement>('[data-testid="question-dock"]')!;
    try {
      await flushAll();
      const region = host.querySelector<HTMLElement>("[data-dialogs-scroll-region]")!;

      // Editing inside a scrolled question keeps scroll and focus
      region.scrollTop = 220;
      const firstField = findTextareaByLabel(host, "Поле 1A");
      firstField.focus();
      await setTextareaValue(firstField, "1A-upd");
      expect([region.scrollTop, document.activeElement]).toEqual([220, firstField]);

      // Enter submits Q1, reveals Q2 start, restores safe dock focus, and blocks repeat/fresh Enter/Space
      pressKey(firstField, "keydown", "Enter", { repeat: false });
      await flushAll();
      expect([respondDialog.mock.calls.length, dock().dataset.dialogId, region.scrollTop, document.activeElement, dock().getAttribute("tabindex")])
        .toEqual([1, "q-long-2", 0, dock(), "-1"]);
      expect(pressKey(dock(), "keydown", "Enter", { repeat: true }).defaultPrevented).toBe(true);
      for (const [type, key] of [["keyup", "Enter"], ["keydown", "Enter"], ["keyup", "Enter"], ["keydown", " "], ["keyup", " "]] as const) {
        pressKey(dock(), type, key, { repeat: false });
      }
      await flushAll();
      expect(respondDialog).toHaveBeenCalledTimes(1);

      // Keyboard submit on scrolled Q2 resets region scroll to start and restores safe dock focus
      now += 600;
      region.scrollTop = 260;
      const submitBtn = host.querySelector<HTMLButtonElement>('[data-testid="question-submit-btn"]')!;
      submitBtn.focus();
      pressKey(submitBtn, "keydown", "Enter", { repeat: false });
      clickAt(submitBtn, { detail: 0 });
      await flushAll();
      expect([respondDialog.mock.calls.length, dock().dataset.dialogId, region.scrollTop, document.activeElement])
        .toEqual([2, "q-long-3", 0, dock()]);
    } finally {
      unmount(component);
    }
  });

  it("handles arrival, navigation, and external close with QuestionNotices after dock across composer, peer dialog, and dock focus", async () => {
    const stores = createTestStores();
    activateSession(stores, [], { status: "waiting_input" });

    const permDialog = makeQuestionDialog({
      requestId: "perm-bg-1",
      kind: "permissions",
      schemaJson: {},
      payloadJson: { reason: "Allow file write", permissions: { fs: true } },
    });
    const [q1, q2, q3, q4] = [1, 2, 3, 4].map((n) =>
      makeQuestionDialog({
        requestId: `q-nav-${n}`,
        payloadJson: { questions: [{ id: `f${n}`, question: `Вопрос ${n}` }] },
      }),
    );
    stores.session.dialogs = [permDialog];

    const component = mount(App, {
      target: host,
      props: { stores, layout: new LayoutStore({ viewportWidth: 320, storage: null }), autoStart: false },
    });
    const dock = () => host.querySelector<HTMLElement>('[data-testid="question-dock"]')!;
    const composer = () => host.querySelector<HTMLTextAreaElement>('textarea[aria-label="Message to agent"]')!;
    try {
      await flushAll();
      const region = host.querySelector<HTMLElement>("[data-dialogs-scroll-region]")!;
      const denyBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="permission-option-permissions_deny"]',
      )!;
      expect(denyBtn).not.toBeNull();
      expect(denyBtn.textContent?.trim()).toBe("Отклонить");

      // Initial arrival while focused in peer dialog keeps scroll and focus
      region.scrollTop = 160;
      denyBtn.focus();
      stores.session.dialogs = [permDialog, q1];
      await flushAll();
      expect([dock().dataset.dialogId, region.scrollTop, document.activeElement]).toEqual(["q-nav-1", 160, denyBtn]);

      // Background arrival keeps scroll and focus inside Q1; Next reveals Q2 start and keeps button focus
      const q1Field = findTextareaByLabel(host, "Вопрос 1");
      q1Field.focus();
      region.scrollTop = 175;
      stores.session.dialogs = [permDialog, q1, q2];
      await flushAll();
      expect([dock().dataset.dialogId, region.scrollTop, document.activeElement]).toEqual(["q-nav-1", 175, q1Field]);

      const nextBtn = host.querySelector<HTMLButtonElement>('button[aria-label="Следующий вопрос"]')!;
      nextBtn.focus();
      region.scrollTop = 180;
      nextBtn.click();
      await flushAll();
      expect([dock().dataset.dialogId, region.scrollTop, document.activeElement]).toEqual(["q-nav-2", 0, nextBtn]);

      // External answer on drafted Q2 renders QuestionNotices after dock; composer keeps focus/selection and dock starts at 0
      stores.session.dialogs = [permDialog, q1, q2, q3, q4];
      await flushAll();
      prefillTextForm(stores, "q-nav-2", [{ id: "f2", question: "Вопрос 2", value: "Черновик Q2" }]);
      composer().value = "draft message";
      composer().focus();
      composer().setSelectionRange(2, 7);
      region.scrollTop = 215;
      stores.session.dialogs = [permDialog, q1, { ...q2, state: "answered" }, q3, q4];
      await flushAll();
      const notices = host.querySelector<HTMLElement>('[data-testid="question-notices"]')!;
      expect(host.querySelectorAll('[data-testid="question-closed-notice"]')).toHaveLength(1);
      expect(dock().compareDocumentPosition(notices) & Node.DOCUMENT_POSITION_FOLLOWING).not.toBe(0);
      expect(host.querySelector('[data-testid="question-notices-jump-btn"]')?.textContent).toContain("(1)");
      expect([dock().dataset.dialogId, region.scrollTop, document.activeElement, composer().selectionStart, composer().selectionEnd])
        .toEqual(["q-nav-1", 0, composer(), 2, 7]);

      // External close while focused in peer dialog keeps scroll and focus
      denyBtn.focus();
      region.scrollTop = 210;
      stores.session.dialogs = [permDialog, { ...q1, state: "cancelled" }, { ...q2, state: "answered" }, q3, q4];
      await flushAll();
      expect([dock().dataset.dialogId, region.scrollTop, document.activeElement]).toEqual(["q-nav-3", 210, denyBtn]);

      // External answer on drafted Q3 while focused inside dock keeps notices after dock, resets scroll to 0, and restores safe dock focus
      const q3Field = findTextareaByLabel(host, "Вопрос 3");
      q3Field.focus();
      await setTextareaValue(q3Field, "Черновик Q3");
      region.scrollTop = 195;
      stores.session.dialogs = [permDialog, { ...q1, state: "cancelled" }, { ...q2, state: "answered" }, { ...q3, state: "answered" }, q4];
      await flushAll();
      expect(host.querySelectorAll('[data-testid="question-closed-notice"]')).toHaveLength(2);
      expect(host.querySelector('[data-testid="question-notices-jump-btn"]')?.textContent).toContain("(2)");
      expect([dock().dataset.dialogId, region.scrollTop, document.activeElement]).toEqual(["q-nav-4", 0, dock()]);
    } finally {
      unmount(component);
    }
  });

  it("keeps second question draft and focus intact when late rejected notice arrives and jumps cleanly to non-activating notices start", async () => {
    let rejectFirst!: (reason: unknown) => void;
    const firstSubmit = new Promise<never>((_resolve, reject) => {
      rejectFirst = reject;
    });
    const respondDialog = vi.fn<ZavodApi["respondDialog"]>().mockReturnValueOnce(firstSubmit);

    const stores = createTestStores({ respondDialog });
    activateSession(stores, [], { status: "waiting_input" });
    const q1 = makeQuestionDialog({
      requestId: "q-late-1",
      payloadJson: { questions: [{ id: "f1", question: "Первый вопрос" }] },
    });
    const q2 = makeQuestionDialog({
      requestId: "q-late-2",
      payloadJson: { questions: [{ id: "f2", question: "Второй вопрос" }] },
    });
    stores.session.dialogs = [q1, q2];
    prefillTextForm(stores, "q-late-1", [{ id: "f1", question: "Первый вопрос", value: "Отвергнутый черновик 1" }]);

    const component = mount(App, {
      target: host,
      props: { stores, layout: new LayoutStore({ viewportWidth: 320, storage: null }), autoStart: false },
    });
    const dock = () => host.querySelector<HTMLElement>('[data-testid="question-dock"]')!;
    try {
      await flushAll();
      const region = host.querySelector<HTMLElement>("[data-dialogs-scroll-region]")!;

      // No jump button while there are no notices
      expect(host.querySelector('[data-testid="question-notices-jump-btn"]')).toBeNull();

      // Submit Q1 -> immediately advances to Q2 while Q1 request is still in flight
      host.querySelector<HTMLButtonElement>('[data-testid="question-submit-btn"]')!.click();
      await flushAll();
      expect(dock().dataset.dialogId).toBe("q-late-2");

      // User scrolls Q2 and types second draft
      region.scrollTop = 180;
      const q2Field = findTextareaByLabel(host, "Второй вопрос");
      q2Field.focus();
      await setTextareaValue(q2Field, "Второй черновик");

      // Late 409 arrives for Q1 -> notice renders after dock without shifting scroll or stealing focus/draft
      rejectFirst(new ApiError(409, "conflict", "Dialog already answered"));
      await flushAll();

      const notices = host.querySelector<HTMLElement>('[data-testid="question-notices"]')!;
      const jumpBtn = host.querySelector<HTMLButtonElement>('[data-testid="question-notices-jump-btn"]')!;
      expect(dock().compareDocumentPosition(notices) & Node.DOCUMENT_POSITION_FOLLOWING).not.toBe(0);
      expect(notices.querySelector('[data-testid="question-unaccepted-text"]')?.textContent).toContain("Отвергнутый черновик 1");
      expect([dock().dataset.dialogId, region.scrollTop, document.activeElement, q2Field.value])
        .toEqual(["q-late-2", 180, q2Field, "Второй черновик"]);
      expect(jumpBtn.textContent).toContain("(1)");
      expect(jumpBtn.className).toContain("min-h-[44px]");

      // Jump button scrolls to notices start and moves focus to non-activating container without losing Q2 draft
      const scrollIntoView = vi.fn();
      notices.scrollIntoView = scrollIntoView;
      jumpBtn.focus();
      jumpBtn.click();
      await flushAll();
      expect(scrollIntoView).toHaveBeenCalledWith({ block: "start" });
      expect([document.activeElement, notices.getAttribute("tabindex"), q2Field.value])
        .toEqual([notices, "-1", "Второй черновик"]);
      pressKey(notices, "keydown", "Enter", { repeat: false });
      pressKey(notices, "keydown", " ", { repeat: false });
      await flushAll();
      expect(host.querySelectorAll('[data-testid="question-closed-notice"]')).toHaveLength(1);

      // Deferring hides jump button (no open question); dismissing notice + restoring keeps jump button absent and Q2 draft intact
      host.querySelector<HTMLButtonElement>('[data-testid="question-defer-btn"]')!.click();
      await flushAll();
      expect(host.querySelector('[data-testid="question-notices-jump-btn"]')).toBeNull();

      host.querySelector<HTMLButtonElement>('[data-testid="question-dismiss-notice-btn"]')!.click();
      await flushAll();
      host.querySelector<HTMLButtonElement>('[data-testid="question-restore-btn"]')!.click();
      await flushAll();
      expect(host.querySelector('[data-testid="question-notices-jump-btn"]')).toBeNull();
      expect(findTextareaByLabel(host, "Второй вопрос").value).toBe("Второй черновик");
    } finally {
      unmount(component);
    }
  });

  it("persists final-step selection in draft when final submit fails", async () => {
    const respondDialog = vi
      .fn<ZavodApi["respondDialog"]>()
      .mockRejectedValueOnce(new ApiError(400, "bad_request", "Validation failed"));
    const stores = createTestStores({ respondDialog });
    activateSession(stores, [], { status: "waiting_input" });
    stores.session.dialogs = [
      makeQuestionDialog({
        requestId: "q-final-fail",
        payloadJson: {
          questions: [
            {
              id: "q1",
              question: "Первый?",
              options: [{ label: "Да" }, { label: "Нет" }],
            },
            {
              id: "q2",
              question: "Второй?",
              options: [{ label: "Альфа" }, { label: "Бета" }],
            },
          ],
        },
      }),
    ];

    const component = mount(App, {
      target: host,
      props: { stores, layout: new LayoutStore({ viewportWidth: 1200, storage: null }), autoStart: false },
    });
    try {
      await flushAll();
      host.querySelector<HTMLButtonElement>('[data-question-option="Да"]')!.click();
      await flushAll();
      const betaBtn = host.querySelector<HTMLButtonElement>('[data-question-option="Бета"]')!;
      betaBtn.click();
      await flushAll();

      expect(respondDialog).toHaveBeenCalledTimes(1);
      // Dock returned on failure and preserved both steps' chosen options in draft.
      expect(stores.dialogs.getEdit("node-local", "sess-1", "q-final-fail").userInputDraft?.q1?.selected).toBe("Да");
      expect(stores.dialogs.getEdit("node-local", "sess-1", "q-final-fail").userInputDraft?.q2?.selected).toBe("Бета");
      if (!host.querySelector('[data-question-option="Бета"]')) {
        host.querySelector<HTMLButtonElement>('[aria-label="Следующий вопрос"]')!.click();
        await flushAll();
      }
      expect(
        host.querySelector<HTMLButtonElement>('[data-question-option="Бета"]')?.getAttribute("aria-pressed"),
      ).toBe("true");
    } finally {
      unmount(component);
    }
  });

  it("suppresses global 1-9 option shortcuts when a popover or permission surface is open", async () => {
    const respondDialog = vi.fn<ZavodApi["respondDialog"]>().mockResolvedValue({
      status: "ok",
    } as never);
    const stores = createTestStores({ respondDialog });
    activateSession(stores, [], { status: "waiting_input" });
    stores.session.dialogs = [
      makeQuestionDialog({
        requestId: "q-hotkey-guard",
        payloadJson: {
          questions: [
            {
              id: "choice",
              question: "Куда идём?",
              options: [{ label: "Вариант А" }, { label: "Вариант Б" }],
            },
          ],
        },
      }),
    ];

    const component = mount(App, {
      target: host,
      props: { stores, layout: new LayoutStore({ viewportWidth: 1400, storage: null }), autoStart: false },
    });
    const fakePopover = document.createElement("div");
    fakePopover.setAttribute("data-popover-content", "");
    const fakePermission = document.createElement("section");
    fakePermission.setAttribute("data-testid", "permission-dock");
    try {
      await flushAll();

      // Open popover suppresses digit shortcut
      document.body.appendChild(fakePopover);
      window.dispatchEvent(new KeyboardEvent("keydown", { key: "1", bubbles: true, cancelable: true }));
      await flushAll();
      expect(respondDialog).not.toHaveBeenCalled();
      fakePopover.remove();

      // Active permission surface suppresses digit shortcut
      document.body.appendChild(fakePermission);
      window.dispatchEvent(new KeyboardEvent("keydown", { key: "1", bubbles: true, cancelable: true }));
      await flushAll();
      expect(respondDialog).not.toHaveBeenCalled();
      fakePermission.remove();

      // Once blocking overlays are closed, digit shortcut submits option 1
      window.dispatchEvent(new KeyboardEvent("keydown", { key: "1", bubbles: true, cancelable: true }));
      await flushAll();
      expect(respondDialog).toHaveBeenCalledTimes(1);
    } finally {
      fakePopover.remove();
      fakePermission.remove();
      unmount(component);
    }
  });
});
