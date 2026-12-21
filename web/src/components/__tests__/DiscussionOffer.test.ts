import { mount, unmount } from "svelte";
import { expect, it, vi } from "vitest";
import App from "../../App.svelte";
import type { Schemas } from "../../gen/client.js";
import { ApiError } from "../../lib/api.js";
import { scheduleCardText } from "../../lib/schedulePresentation.js";
import { LayoutStore } from "../../stores/layout.svelte.js";
import { activateSession, createTestStores, flushAll } from "./shellFixtures.js";

async function render(gitlab = true) {
  window.history.replaceState(null, "", "/");
  const url = gitlab ? "https://git.example.test/team/sub/project/-/merge_requests/125" : "https://github.com/org/repo/pull/125";
  const view: Schemas["SessionSchedules"] = {
    nodeId: "node-local", sessionId: "sess-1", nodeEpoch: "epoch-1", seq: 7, enabled: true,
    archived: false, playbooks: [], discussionTargets: [url], reviewTargets: [], results: [],
    rules: [{
      id: "offer", sessionId: "sess-1", revision: 7, state: "paused",
      spec: { reviewUrl: url, discussion: "offer", at: "", zone: "", daily: false,
        condition: "Есть вопросы по коду", reason: "Проверь замечания" },
    }],
  };
  const getSessionSchedules = vi.fn(async () => structuredClone(view));
  const changeSchedule = vi.fn(async (_node: string, _session: string, _body: Schemas["ScheduleChange"]) => {
    view.rules = [];
    view.seq++;
  });
  const stores = createTestStores({ getSessionSchedules, changeSchedule });
  activateSession(stores);
  stores.composer.setDraftText("node-local", "sess-1", "А что с миграциями?");
  const summary = stores.shell.getSessionSummary("node-local", "sess-1")!;
  summary.scheduleSeq = 7;
  summary.changeRequests = [{
    provider: gitlab ? "gitlab" : "github", host: new URL(url).host, repoPath: gitlab ? "team/sub/project" : "org/repo",
    number: 125, source: "manual", state: "open", ciState: "passed", url, updatedAt: "2026-12-11T10:05:00Z",
  }];
  const layout = new LayoutStore({ viewportWidth: gitlab ? 320 : 1440, storage: null });
  const host = document.createElement("div");
  document.body.appendChild(host);
  const app = mount(App, { target: host, props: { stores, layout, autoStart: false } });
  const offer = () => host.querySelector<HTMLElement>('[data-testid="discussion-offer"]');
  async function press(label: string) {
    const btn = [...offer()!.querySelectorAll("button")].find(b =>
      b.textContent?.trim() === label || b.getAttribute("aria-label")?.startsWith(label));
    expect(btn, label).toBeDefined();
    btn!.click();
    await flushAll();
  }
  await flushAll();
  return { offer, host, press, url, changeSchedule, getSessionSchedules, summary, view,
    async destroy() { await unmount(app); stores.destroy(); host.remove(); },
  };
}

it("accepts all GitLab replies in one tap without sending the job, condition or draft", async () => {
  const { offer, host, press, url, changeSchedule, getSessionSchedules, destroy } = await render();
  try {
    expect(offer()?.textContent).toContain("MR !125");
    expect(offer()?.textContent).toContain("git.example.test/team/sub/project");
    expect(getSessionSchedules).toHaveBeenCalledTimes(1);
    expect(changeSchedule).not.toHaveBeenCalled();
    await press("Уведомлять обо всех");
    expect(changeSchedule).toHaveBeenCalledWith("node-local", "sess-1", {
      action: "accept_discussion", ruleId: "offer", expectedSeq: 7,
      spec: { at: "", zone: "", daily: false, discussion: "all", reviewUrl: url, reason: "Комментарии и ревью" },
    });
    expect(offer()).toBeNull();
    expect(host.querySelector<HTMLTextAreaElement>(".composer-textarea")?.value).toBe("А что с миграциями?");
  } finally { await destroy(); }
});

it("rejects silently and never presents the offer as a resumable paused schedule", async () => {
  const { offer, host, press, changeSchedule, destroy } = await render();
  try {
    host.querySelector<HTMLButtonElement>('[data-testid="session-schedules"]')!.click();
    await flushAll();
    expect(document.getElementById("schedule-rule-offer")).toBeNull();
    document.querySelector<HTMLElement>('[data-testid="schedule-dialog"]')!.dispatchEvent(
      new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    await flushAll();
    await press("Отклонить предложение");
    expect(changeSchedule).toHaveBeenCalledWith("node-local", "sess-1", {
      action: "cancel", ruleId: "offer", expectedSeq: 7,
    });
    expect(offer()).toBeNull();
  } finally { await destroy(); }
});

it("keeps editing separate from the GitHub chat and submits only the chosen authority", async () => {
  const { offer, host, press, url, changeSchedule, destroy } = await render(false);
  try {
    expect(offer()?.textContent).toContain("PR #125");
    await press("Уведомлять по условию");
    expect(offer()?.textContent).toContain("Когда уведомлять меня");
    expect(offer()?.textContent).not.toContain("Проверь замечания");
    expect(offer()?.textContent).not.toContain("Разрешить автозапуск");
    await press("Изменить условие");
    const editor = offer()!.querySelector("textarea")!;
    editor.value = "Нужны правки";
    editor.dispatchEvent(new Event("input", { bubbles: true }));
    editor.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    await flushAll();
    await press("Следить за PR #125?");
    await press("Готово");
    expect(changeSchedule).not.toHaveBeenCalled();
    changeSchedule.mockRejectedValueOnce(new ApiError(400, "bad_request", "unavailable"));
    await press("Включить уведомления");
    expect(changeSchedule.mock.calls[0][2].spec).toEqual({
      reviewUrl: url, at: "", zone: "", daily: false, condition: "Нужны правки", discussion: "notify", reason: "Важные ответы",
    });
    expect(offer()?.textContent).toContain("Не удалось включить отбор");
    await press("Назад");
    expect(document.activeElement?.textContent?.trim()).toBe("Уведомлять по условию");
    await press("Запускать агента по условию");
    expect(offer()?.textContent).toContain("Нужны правки");
    expect(offer()?.textContent).toContain("Что отправить агенту");
    expect(offer()?.textContent).toContain("Проверь замечания");
    expect(offer()?.textContent).toContain("со всеми его инструментами");
    expect(changeSchedule).toHaveBeenCalledTimes(1);
    await press("Разрешить автозапуск");
    expect(changeSchedule.mock.calls[1][2].spec).toEqual({
      reviewUrl: url, at: "", zone: "", daily: false, condition: "Нужны правки", discussion: "work", reason: "Проверь замечания",
    });
    expect(host.querySelector<HTMLTextAreaElement>(".composer-textarea")?.value).toBe("А что с миграциями?");
  } finally { await destroy(); }
});

it("can dismiss a pending offer after its project is unlinked without another schedule change", async () => {
  const { summary, view, offer, changeSchedule, press, destroy } = await render();
  try {
    view.discussionTargets = [];
    summary.changeRequests = [];
    await flushAll();
    expect(offer()?.textContent).toContain("наблюдение недоступно");
    expect(offer()?.textContent).not.toContain("Уведомлять обо всех");
    await press("Отклонить предложение");
    expect(changeSchedule.mock.calls[0][2].action).toBe("cancel");
  } finally { await destroy(); }
});

it("does not transfer consent to stale or foreign snapshots", async () => {
  const { summary, view, offer, changeSchedule, destroy } = await render();
  try {
    expect(offer()).not.toBeNull();
    view.nodeEpoch = "another";
    view.seq = summary.scheduleSeq = 8;
    await flushAll();
    expect(offer()).toBeNull();
    expect(changeSchedule).not.toHaveBeenCalled();
  } finally { await destroy(); }
});

it("distinguishes discussion watches from existing review-only waits", () => {
  const review = { count: 1, automatic: 0, waiting: true, kind: "review" };
  expect(scheduleCardText({ ...review, target: "!125" })).toBe("Ждёт ответа в MR !125");
  expect(scheduleCardText({ ...review, target: "#125" })).toBe("Ждёт ответа в PR #125");
  expect(scheduleCardText({ ...review, target: "125" })).toBe("Ждёт ревью PR #125");
});
