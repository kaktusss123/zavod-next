import { mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import type { XRayDialogEntry, XRayDialogSeries } from "../../lib/dialogHistory.js";
import DialogHistoryCard from "../feed/DialogHistoryCard.svelte";
import { flushAll } from "./shellFixtures.js";

function makeEntry(overrides: Partial<XRayDialogEntry> = {}): XRayDialogEntry {
  return {
    requestId: "req-1",
    streamId: "stream-root",
    seq: 1,
    updatedSeq: 1,
    createdAt: "2026-12-11T20:00:00Z",
    prompt: "The agent has 2 questions.",
    state: "answered",
    secretRedacted: false,
    lines: [
      {
        id: "q1",
        label: "Какой вариант делаем для running-сессий?",
        question: "Какой вариант делаем для running-сессий?",
        value: "Запретить откладывать running вообще",
        isSecret: false,
      },
      {
        id: "q2",
        label: "Запустить визуальную проверку через Playwright?",
        question: "Запустить визуальную проверку через Playwright?",
        value: "Да — снять скриншоты",
        isSecret: false,
      },
    ],
    ...overrides,
  };
}

function makeSeries(entries: XRayDialogEntry[]): XRayDialogSeries {
  return {
    kind: "dialog_series",
    id: "series-1",
    entries,
  };
}

describe("DialogHistoryCard", () => {
  let host: HTMLDivElement;

  beforeEach(() => {
    host = document.createElement("div");
    document.body.appendChild(host);
  });

  afterEach(() => {
    host.remove();
  });

  it("omits redundant header and transport badge for answered multi-question prompt", async () => {
    const component = mount(DialogHistoryCard, {
      target: host,
      props: { series: makeSeries([makeEntry()]) },
    });

    try {
      await flushAll();
      const card = host.querySelector<HTMLElement>('[data-testid="dialog-history-card"]')!;
      expect(card).not.toBeNull();
      expect(card.textContent).not.toContain("Ответы на вопросы");
      expect(card.textContent).not.toContain("Записано в процесс");
      expect(card.textContent).not.toContain("Подтверждено исполнителем");
      expect(card.textContent).not.toContain("Ответ передан");

      const terms = card.querySelectorAll("dl dt");
      const defs = card.querySelectorAll("dl dd");
      expect(terms).toHaveLength(2);
      expect(defs).toHaveLength(2);
      expect(terms[0].textContent).toContain("1");
      expect(terms[0].textContent).toContain("Какой вариант делаем для running-сессий?");
      expect(defs[0].textContent).toContain("Запретить откладывать running вообще");
      expect(terms[1].textContent).toContain("2");
      expect(defs[1].textContent).toContain("Да — снять скриншоты");
    } finally {
      unmount(component);
    }
  });

  it("shows status badge for non-happy multi-question states and custom prompt headers", async () => {
    const component = mount(DialogHistoryCard, {
      target: host,
      props: {
        series: makeSeries([
          makeEntry({
            requestId: "req-failed",
            prompt: "Настройка деплоя",
            state: "failed",
          }),
        ]),
      },
    });

    try {
      await flushAll();
      const card = host.querySelector<HTMLElement>('[data-testid="dialog-history-card"]')!;
      expect(card.textContent).toContain("Настройка деплоя");
      expect(card.textContent).toContain("Не доставлено");
    } finally {
      unmount(component);
    }
  });

  it("renders single-question answer with muted question and emphasized answer without badge", async () => {
    const component = mount(DialogHistoryCard, {
      target: host,
      props: {
        series: makeSeries([
          makeEntry({
            requestId: "req-single",
            prompt: "Выбрать окружение?",
            lines: [
              {
                id: "env",
                label: "Выбрать окружение?",
                question: "Выбрать окружение?",
                value: "staging",
                isSecret: false,
              },
            ],
          }),
        ]),
      },
    });

    try {
      await flushAll();
      const card = host.querySelector<HTMLElement>('[data-testid="dialog-history-card"]')!;
      const questionEl = card.querySelector("p")!;
      expect(questionEl.textContent?.trim()).toBe("Выбрать окружение?");
      expect(questionEl.className).toContain("text-text-muted");
      expect(card.textContent).toContain("staging");
      expect(card.textContent).not.toContain("Записано в процесс");
      expect(card.querySelector("dl")).toBeNull();
    } finally {
      unmount(component);
    }
  });

  it("falls back to line label when only one question in a generic multi-prompt has a value", async () => {
    const component = mount(DialogHistoryCard, {
      target: host,
      props: {
        series: makeSeries([
          makeEntry({
            requestId: "req-partial",
            prompt: "Вопросы агента (2)",
            lines: [
              {
                id: "q1",
                label: "Нужен ли рестарт?",
                question: "Нужен ли рестарт?",
                value: "Нет",
                isSecret: false,
              },
              {
                id: "q2",
                label: "Пропущенный вопрос",
                question: "Пропущенный вопрос",
                value: null,
                isSecret: false,
              },
            ],
          }),
        ]),
      },
    });

    try {
      await flushAll();
      const card = host.querySelector<HTMLElement>('[data-testid="dialog-history-card"]')!;
      expect(card.textContent).toContain("Нужен ли рестарт?");
      expect(card.textContent).toContain("Нет");
      expect(card.textContent).not.toContain("Вопросы агента (2)");
    } finally {
      unmount(component);
    }
  });

  it("renders cancelled dialog without answers and series summary without transport verbs", async () => {
    const component = mount(DialogHistoryCard, {
      target: host,
      props: {
        series: makeSeries([
          makeEntry({
            requestId: "req-a",
            prompt: "Продолжить?",
            state: "answered",
            lines: [
              {
                id: "cont",
                label: "Продолжить?",
                question: "Продолжить?",
                value: "Да",
                isSecret: false,
              },
            ],
          }),
          makeEntry({
            requestId: "req-b",
            prompt: "Очистить кэш?",
            state: "cancelled",
            lines: [],
          }),
        ]),
      },
    });

    try {
      await flushAll();
      const card = host.querySelector<HTMLElement>('[data-testid="dialog-history-card"]')!;
      expect(
        card.querySelector('[data-testid="dialog-series-summary"]')?.textContent,
      ).toContain("Ответы на вопросы · 1 из 2, закрыто 1");
      expect(card.textContent).toContain("Очистить кэш?");
      expect(card.textContent).toContain("Отменён");
    } finally {
      unmount(component);
    }
  });
});
