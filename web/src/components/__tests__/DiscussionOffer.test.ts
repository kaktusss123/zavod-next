import { mount, unmount } from "svelte";
import { expect, it, vi } from "vitest";
import App from "../../App.svelte";
import type { Schemas } from "../../gen/client.js";
import { ApiError } from "../../lib/api.js";
import { scheduleCardText } from "../../lib/schedulePresentation.js";
import { LayoutStore } from "../../stores/layout.svelte.js";
import { activateSession, createTestStores, flushAll } from "./shellFixtures.js";

async function render(gitlab = true, permissionMode?: string) {
  window.history.replaceState(null, "", "/");
  const url = gitlab ? "https://git.example.test/team/sub/project/-/merge_requests/125" : "https://github.com/org/repo/pull/125";
  const view: Schemas["SessionSchedules"] = {
    nodeId: "node-local", sessionId: "sess-1", nodeEpoch: "epoch-1", seq: 7, enabled: true,
    archived: false, playbooks: [], discussionTargets: [url], reviewTargets: [], results: [],
    rules: [{
      id: "offer", sessionId: "sess-1", revision: 7, state: "paused",
      spec: { reviewUrl: url, discussion: "offer", at: "", zone: "", daily: false,
        condition: "Есть вопросы по коду", reason: "Разберу новые замечания" },
    }],
  };
  const getSessionSchedules = vi.fn(async () => structuredClone(view));
  const changeSchedule = vi.fn(async (_node: string, _session: string, _body: Schemas["ScheduleChange"]) => {
    view.rules = [];
    view.seq++;
  });
  const stores = createTestStores({ getSessionSchedules, changeSchedule });
  activateSession(stores);
  if (permissionMode && stores.session.session) {
    stores.session.session.permissionMode = permissionMode;
  }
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

it("accepts GitLab watch in one click with proactive work mode without touching composer draft", async () => {
  const { offer, host, press, url, changeSchedule, getSessionSchedules, destroy } = await render();
  try {
    expect(offer()?.textContent).toContain("MR !125");
    expect(offer()?.querySelector('[title="git.example.test/team/sub/project"]')).not.toBeNull();
    expect(offer()?.textContent).toContain("Разберу новые замечания");
    expect(offer()?.querySelector('[role="radiogroup"]')).toBeNull();
    expect(offer()?.querySelector('[data-testid="discussion-offer-details"]')).toBeNull();
    offer()?.querySelector<HTMLButtonElement>('[data-testid="discussion-offer-info"]')?.click();
    await flushAll();
    const details = offer()?.querySelector('[data-testid="discussion-offer-details"]');
    expect(details?.textContent).toContain("без правок кода");
    expect(details?.textContent).toContain("Есть вопросы по коду");
    expect(getSessionSchedules).toHaveBeenCalledTimes(1);
    expect(changeSchedule).not.toHaveBeenCalled();

    await press("Следить");
    expect(changeSchedule).toHaveBeenCalledWith("node-local", "sess-1", {
      action: "accept_discussion", ruleId: "offer", expectedSeq: 7,
      spec: {
        at: "", zone: "", daily: false, discussion: "work", reviewUrl: url,
        condition: "Есть вопросы по коду", reason: "Разберу новые замечания",
      },
    });
    expect(offer()).toBeNull();
    expect(host.querySelector<HTMLTextAreaElement>(".composer-textarea")?.value).toBe("А что с миграциями?");
  } finally { await destroy(); }
});

it("opens schedules from a snoozed card bell without unsnoozing the session", async () => {
  window.history.replaceState(null, "", "/");
  const getSessionSchedules = vi.fn(async (): Promise<Schemas["SessionSchedules"]> => ({
    nodeId: "node-local", sessionId: "sess-1", nodeEpoch: "epoch-1", seq: 3, enabled: true,
    archived: false, playbooks: [], discussionTargets: [], reviewTargets: [], results: [],
    rules: [{
      id: "r1", sessionId: "sess-1", revision: 3, state: "active",
      spec: { at: "2027-01-01T10:00", zone: "UTC", daily: false, reason: "Напомни" },
      nextAt: "2027-01-01T10:00:00Z",
    }],
  }));
  const stores = createTestStores({ getSessionSchedules });
  activateSession(stores);
  const summary = stores.shell.getSessionSummary("node-local", "sess-1")!;
  summary.scheduleSeq = 3;
  summary.schedule = { ruleId: "r1", count: 1, automatic: 0, waiting: true, kind: "timer", nextAt: "2027-01-01T10:00:00Z" };
  stores.snooze.snoozeTimed("node-local", "sess-1", Date.now() + 86_400_000, { silent: true });
  const layout = new LayoutStore({ viewportWidth: 1440, storage: null });
  const appHost = document.createElement("div");
  document.body.appendChild(appHost);
  const app = mount(App, { target: appHost, props: { stores, layout, autoStart: false } });
  try {
    await flushAll();
    const timedToggle = appHost.querySelector<HTMLButtonElement>('[data-testid="snoozed-timed-section"] button');
    expect(timedToggle).not.toBeNull();
    timedToggle!.click();
    await flushAll();
    const bell = appHost.querySelector<HTMLButtonElement>('[data-testid="session-card-node-local-sess-1"] [data-testid="card-schedule"]');
    expect(bell).not.toBeNull();
    bell!.click();
    await flushAll();
    expect(stores.snooze.get("node-local", "sess-1")).not.toBeNull();
    expect(document.querySelector('[data-testid="schedule-dialog"]')).not.toBeNull();
    // Selecting the card body itself still wakes the snoozed session as before.
    const cardBtn = appHost.querySelector<HTMLButtonElement>('[data-testid="session-card-node-local-sess-1"] [data-session-select-btn]');
    expect(cardBtn).not.toBeNull();
    cardBtn!.click();
    await flushAll();
    expect(stores.snooze.get("node-local", "sess-1")).toBeNull();
  } finally {
    await unmount(app);
    stores.destroy();
    appHost.remove();
  }
});

it("rejects silently without touching draft and never presents the offer as a resumable paused schedule", async () => {
  const { offer, host, press, changeSchedule, destroy } = await render();
  try {
    host.querySelector<HTMLButtonElement>('[data-testid="session-schedules"]')!.click();
    await flushAll();
    expect(document.getElementById("schedule-rule-offer")).toBeNull();
    document.querySelector<HTMLElement>('[data-testid="schedule-dialog"]')!.dispatchEvent(
      new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    await flushAll();
    await press("Не следить");
    expect(changeSchedule).toHaveBeenCalledWith("node-local", "sess-1", {
      action: "cancel", ruleId: "offer", expectedSeq: 7,
    });
    expect(offer()).toBeNull();
    expect(host.querySelector<HTMLTextAreaElement>(".composer-textarea")?.value).toBe("А что с миграциями?");
  } finally { await destroy(); }
});

it("keeps offer open on server error, surfaces elevated permission mode, and allows retry", async () => {
  const { offer, host, press, url, changeSchedule, destroy } = await render(false, "full-access");
  try {
    expect(offer()?.textContent).toContain("PR #125");
    expect(offer()?.querySelector('[data-testid="discussion-offer-permission"]')?.textContent).toContain("Полный доступ");
    expect(offer()?.getAttribute("data-elevated")).toBe("true");

    changeSchedule.mockRejectedValueOnce(new ApiError(400, "bad_request", "unavailable"));
    await press("Следить");
    expect(offer()?.textContent).toContain("Не удалось включить отбор");
    expect(offer()).not.toBeNull();

    await press("Следить");
    expect(changeSchedule).toHaveBeenCalledTimes(2);
    expect(changeSchedule.mock.calls[1][2].spec).toEqual({
      reviewUrl: url, at: "", zone: "", daily: false,
      condition: "Есть вопросы по коду", discussion: "work", reason: "Разберу новые замечания",
    });
    expect(offer()).toBeNull();
    expect(host.querySelector<HTMLTextAreaElement>(".composer-textarea")?.value).toBe("А что с миграциями?");
  } finally { await destroy(); }
});

it("can dismiss a pending offer after its project is unlinked without showing watch CTA", async () => {
  const { summary, view, offer, changeSchedule, press, destroy } = await render();
  try {
    view.discussionTargets = [];
    summary.changeRequests = [];
    await flushAll();
    expect(offer()?.textContent).toContain("наблюдение недоступно");
    expect(offer()?.querySelector('[data-testid="discussion-offer-submit"]')).toBeNull();
    await press("Скрыть");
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
