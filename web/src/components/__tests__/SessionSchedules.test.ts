import { mount, unmount } from "svelte";
import { fromStore, writable } from "svelte/store";
import { expect, it, vi } from "vitest";
import type { NodeInfo, Schemas, Session, SessionSummary } from "../../gen/client.js";
import { ApiError } from "../../lib/api.js";
import {
  DEFAULT_DISCUSSION_CONDITION,
  resolveDiscussionFilterModel,
  type DiscussionFilterModel,
} from "../../lib/schedulePresentation.js";
import SessionSchedules from "../feed/SessionSchedules.svelte";
import { flushAll, makeSession } from "./shellFixtures.js";

const summary: SessionSummary = {
  ...makeSession(), nodeId: "work", scheduleSeq: 7, queuedCount: 0, pendingDialogsCount: 0,
};

async function open(
  online = true,
  seq: number | null = 7,
  epoch = "v1",
  extra?: {
    onQuote?: (node: string, session: string, text: string) => boolean;
    onOpenTurn?: (turnId: string) => boolean;
    node?: NodeInfo;
    filterModel?: DiscussionFilterModel;
    chatModelLabel?: string;
    onEnsureTriggerSettings?: () => void;
    onOpenTriggerModelSettings?: (triggerEl?: HTMLElement | null) => void;
  },
) {
  const view: Schemas["SessionSchedules"] = {
    nodeId: "work", sessionId: summary.id, nodeEpoch: epoch, seq: 7, enabled: false,
    archived: false, rules: [], results: [], reviewTargets: [],
  };
  const source = writable({ ...summary, scheduleSeq: seq ?? undefined });
  const current = fromStore(source);
  const profileSource = writable<Pick<Session, "modelId" | "thinkingLevel" | "serviceTier" | "permissionMode" | "nativeSessionId">>({
    modelId: "local/model", thinkingLevel: "off", permissionMode: "default", nativeSessionId: "hist-1",
  });
  const currentProfile = fromStore(profileSource);
  const onlineStore = writable(online);
  const currentOnline = fromStore(onlineStore);
  const epochStore = writable("v1");
  const currentEpoch = fromStore(epochStore);
  const api = {
    getSessionSchedules: vi.fn(async () => structuredClone(view)),
    setSessionChangeRequestLink: vi.fn(async (_nodeId: string, _sessionId: string, body: { url: string; linked: boolean }) => {
      view.reviewCandidates = view.reviewCandidates?.filter(url => url !== body.url);
      view.reviewTargets.push(body.url);
      return { changeRequests: [] };
    }),
    changeSchedule: vi.fn(async (_nodeId: string, _sessionId: string, _body: Schemas["ScheduleChange"]) => { view.enabled = true; }),
  };
  const component = mount(SessionSchedules, {
    target: document.body,
    props: {
      api,
      get summary() { return current.current; },
      get profile() { return currentProfile.current; },
      node: extra?.node,
      filterModel: extra?.filterModel,
      chatModelLabel: extra?.chatModelLabel,
      get epoch() { return currentEpoch.current; },
      owner: "Work",
      get online() { return currentOnline.current; },
      compact: true,
      onQuote: extra?.onQuote,
      onOpenTurn: extra?.onOpenTurn,
      onEnsureTriggerSettings: extra?.onEnsureTriggerSettings,
      onOpenTriggerModelSettings: extra?.onOpenTriggerModelSettings,
    },
  });
  await flushAll();
  expect(api.getSessionSchedules).toHaveBeenCalledTimes(online && seq ? 1 : 0);
  document.querySelector<HTMLButtonElement>('[data-testid="session-schedules"]')!.click();
  await flushAll();
  const dialog = document.querySelector<HTMLElement>('[data-testid="schedule-dialog"]')!;
  const refresh = async (harness = summary.harness) => {
    view.seq++;
    source.set({ ...summary, harness, scheduleSeq: view.seq });
    await flushAll();
  };
  const setSummary = async (patch: Partial<SessionSummary>) => {
    source.update((prev) => ({ ...prev, ...patch }));
    await flushAll();
  };
  const setProfile = async (patch: Partial<Pick<Session, "modelId" | "thinkingLevel" | "serviceTier" | "permissionMode" | "nativeSessionId">>) => {
    profileSource.update((prev) => ({ ...prev, ...patch }));
    await flushAll();
  };
  const setOnline = async (next: boolean) => {
    onlineStore.set(next);
    await flushAll();
  };
  const setEpoch = async (next: string) => {
    view.nodeEpoch = next;
    epochStore.set(next);
    await flushAll();
  };
  const button = (name: string) => [...dialog.querySelectorAll("button")].find((b) => b.textContent?.trim() === name)!;
  return { api, dialog, component, view, refresh, setSummary, setProfile, setOnline, setEpoch, button };
}

it("offers branch PRs before setup and confirms only the chosen one without starting a watch", async () => {
  const { component, api, button, view, refresh } = await open();
  try {
    const first = "https://github.com/acme/app/pull/24";
    const second = "https://github.com/acme/app/pull/42";
    view.reviewCandidates = [first];
    await refresh();
    expect(button("Подтвердить acme/app/pull/24")).toBeDefined();
    view.reviewCandidates.push(second);
    await refresh();
    expect(api.setSessionChangeRequestLink).not.toHaveBeenCalled();
    button("Подтвердить acme/app/pull/42").click();
    await flushAll();
    expect(api.setSessionChangeRequestLink).toHaveBeenCalledExactlyOnceWith("work", summary.id, { url: second, linked: true });
    expect(api.changeSchedule).not.toHaveBeenCalled();
    expect(button("Подтвердить acme/app/pull/24")).toBeDefined();
    expect(button("Подтвердить acme/app/pull/42")).toBeUndefined();
  } finally { await unmount(component); }
});

it("requires explicit operator consent and uses the schedule revision from the owner", async () => {
  const { component, api, dialog } = await open();
  try {
    expect(api.getSessionSchedules).toHaveBeenCalledWith("work", summary.id);
    expect(dialog.querySelector('[data-testid="schedule-new-btn"]')).toBeNull();
    const grant = [...dialog.querySelectorAll("button")].find((b) => b.textContent?.includes("Включить автоматизации"));
    grant!.click();
    await flushAll();
    expect(api.changeSchedule).toHaveBeenCalledWith("work", summary.id, { action: "enable", expectedSeq: 7 });
    expect(dialog.querySelector('[data-testid="schedule-new-btn"]')?.textContent?.trim()).toBe("Добавить");
  } finally {
    await unmount(component);
  }
});

it.each([
  [false, 7, "Нет связи"],
  [true, null, "автоматизации недоступны"],
] as const)("does not read offline or unsupported sessions (%s, %s)", async (online, seq, message) => {
  const { component, api, dialog } = await open(online, seq);
  try {
    expect(dialog.textContent).toContain(message);
    expect(api.getSessionSchedules).not.toHaveBeenCalled();
  } finally {
    await unmount(component);
  }
});

it.each([false, true])("keeps input across a check and guards concurrent edits (editing = %s)", async (editing) => {
  const { component, dialog, api, view, refresh, button } = await open();
  try {
    view.enabled = true;
    const spec = { reason: "initial", zone: "UTC", at: "08:00", daily: true };
    view.rules.push({ id: "daily", sessionId: summary.id, revision: 7, state: "active", spec });
    await refresh();
    button(editing ? "Изменить" : "Добавить").click();
    await flushAll();
    const reason = dialog.querySelector<HTMLTextAreaElement>("form textarea")!;
    reason.value = "local";
    reason.dispatchEvent(new Event("input", { bubbles: true }));
    await refresh();
    expect(reason.value).toBe("local");
    expect(button("Сохранить").disabled).toBe(false);
    if (editing) {
      spec.reason = "remote";
      view.rules[0].revision++;
      await refresh();
      expect(button("Сохранить").disabled).toBe(true);
      expect(dialog.textContent).toContain("remote");
      expect(reason.value).toBe("local");
      expect(api.changeSchedule).not.toHaveBeenCalled();
      button("Оставить мои правки").click();
      await flushAll();
    }
    dialog.querySelector("form")!.dispatchEvent(new Event("submit", { cancelable: true }));
    await flushAll();
    expect(api.changeSchedule).toHaveBeenCalledWith("work", summary.id, expect.objectContaining({
      expectedSeq: view.seq, action: editing ? "edit" : "create", spec: expect.objectContaining({ reason: "local" }),
    }));
  } finally {
    await unmount(component);
  }
});

it("waits for the edit receipt before treating a revision change as a conflict", async () => {
  const { api, component, view, refresh, dialog, button } = await open();
  try {
    view.enabled = true;
    view.rules = [{
      id: "daily", sessionId: summary.id, revision: 7, state: "active",
      spec: { reason: "Before", zone: "UTC", at: "08:00", daily: true },
    }];
    await refresh();
    button("Изменить").click();
    await flushAll();
    let reject!: (err: Error) => void;
    api.changeSchedule.mockImplementationOnce(() => new Promise<void>((_, fail) => { reject = fail; }));
    dialog.querySelector("form")!.dispatchEvent(new Event("submit", { cancelable: true }));
    await flushAll();
    view.rules[0].revision++;
    await refresh();
    expect(dialog.textContent).not.toContain("Автоматизация изменилась");
    reject(new ApiError(409, "conflict", "Stale revision"));
    await flushAll();
    expect(button("Оставить мои правки").disabled).toBe(false);
    expect(button("Сохранить").disabled).toBe(true);
  } finally { await unmount(component); }
});

it("shows active rules before alerts and renders a single history card for a quiet success", async () => {
  const { component, dialog, view, refresh } = await open();
  try {
    view.enabled = true;
    const spec = { reason: "source failed", at: "2099-01-01T11:00", zone: "UTC", daily: false };
    view.rules = [
      { id: "failed", revision: 6, sessionId: summary.id, state: "completed", spec, alert: "unavailable" },
      { id: "quiet", revision: 5, sessionId: summary.id, state: "completed", spec: { ...spec, reason: "quiet" } },
      { id: "active", revision: 4, sessionId: summary.id, state: "active", spec: { ...spec, reason: "pending" } },
    ];
    const stamp = "2026-01-01T10:00:00Z";
    view.results = [{ ruleId: "quiet", reason: "quiet", outcome: "reviewed", dueAt: stamp, checkedAt: stamp }];
    await refresh();
    // History starts collapsed in the modal footer; open rules and alerts are visible immediately.
    expect(dialog.querySelector('[data-testid="schedule-history-section"]')).toBeNull();
    const historyBtn = dialog.querySelector<HTMLButtonElement>('[data-testid="schedule-history-toggle"]');
    expect(historyBtn?.textContent?.trim()).toBe("История запусков (1)");
    historyBtn!.click();
    await flushAll();
    const cards = dialog.querySelectorAll("section[id^=schedule-rule-], details[id^=schedule-result-]");
    expect(cards).toHaveLength(3);
    expect(cards[0].textContent).toContain("pending");
    expect(cards[1].textContent).toContain("Не удалось проверить ревью");
    expect(cards[1].textContent).not.toContain("Выполнено");
    expect(cards[2].textContent).toContain("Ревью получено");
  } finally {
    await unmount(component);
  }
});

it("displays only the current owner's saved wait in a snoozed chat with the drawer closed", async () => {
  const { api, component, dialog, view, setOnline, setSummary } = await open();
  try {
    view.enabled = true;
    view.rules = [{ id: "w", sessionId: summary.id, revision: view.seq, state: "active",
      spec: { reason: "Only notify me", at: "09:00", daily: true, zone: "UTC" } }];
    dialog.querySelector<HTMLButtonElement>('button[aria-label="Закрыть"]')!.click();
    await flushAll();
    expect(component.savedWait()).toBeUndefined();
    api.getSessionSchedules.mockClear();
    await setSummary({ snoozeIndefinite: true });
    expect(component.savedWait()?.rule.spec.reason).toBe("Only notify me");
    expect(component.savedWait()?.rule.continuation).toBeUndefined();
    await setSummary({ title: "Renamed" });
    expect(api.getSessionSchedules).toHaveBeenCalledTimes(1);
    await setOnline(false);
    expect(component.savedWait()).toBeUndefined();
    view.rules[0].continuation = "here";
    await setOnline(true);
    expect(component.savedWait()?.rule.continuation).toBe("here");
    // Completing the previous turn advances the page without editing the new wait.
    await setSummary({ scheduleSeq: ++view.seq });
    expect(component.savedWait()?.rule.id).toBe("w");
    view.rules.push({ ...view.rules[0], id: "notice", revision: ++view.seq, continuation: undefined });
    await setSummary({ scheduleSeq: view.seq });
    expect(component.savedWait()).toMatchObject({ total: 2, here: 1, rule: { id: "notice" } });
    // Event watch wins over a more recently edited timer in both summary.ruleId and fallback ordering.
    view.rules = [
      { ...view.rules[0], id: "review-rule", revision: 7, watch: { initialHead: "a", head: "a", unavailable: false } },
      { ...view.rules[0], id: "timer-newer", revision: ++view.seq, watch: undefined, nextAt: "2027-01-01T10:00:00Z" },
    ];
    await setSummary({
      scheduleSeq: view.seq,
      schedule: { ruleId: "review-rule", count: 2, automatic: 1, waiting: true, kind: "review", target: "#42" },
    });
    expect(component.savedWait()?.rule.id).toBe("review-rule");
    await setSummary({
      scheduleSeq: view.seq,
      schedule: { count: 2, automatic: 1, waiting: true, kind: "review", target: "#42" },
    });
    expect(component.savedWait()?.rule.id).toBe("review-rule");
    await setSummary({ scheduleSeq: view.seq + 1 });
    expect(component.savedWait()).toBeUndefined();
    view.seq += 2;
    view.rules[0].revision = view.seq;
    view.nodeEpoch = "other";
    await setSummary({ scheduleSeq: view.seq });
    expect(component.savedWait()).toBeUndefined();
  } finally { await unmount(component); }
});

it("saves a notification without a deadline or a time zone", async () => {
  const { api, component, dialog, view, refresh, button } = await open();
  try {
    view.enabled = true;
    const reviewUrl = "https://github.com/example/project/pull/11";
    view.reviewTargets = [reviewUrl];
    await refresh();
    button("Следить за изменениями").click();
    await flushAll();
    const target = dialog.querySelector("select")!;
    target.value = reviewUrl;
    target.dispatchEvent(new Event("change", { bubbles: true }));
    const reason = dialog.querySelector<HTMLTextAreaElement>("form textarea")!;
    reason.value = "Notify";
    reason.dispatchEvent(new Event("input", { bubbles: true }));
    await flushAll();
    expect(dialog.querySelector<HTMLInputElement>("input[type='datetime-local']")).toMatchObject({ value: "", required: false });
    expect(button("Сохранить").disabled).toBe(false);
    button("Сохранить").click();
    await flushAll();
    expect(api.changeSchedule).toHaveBeenCalledWith("work", summary.id, {
      action: "watch", expectedSeq: 8, spec: { reviewUrl, reason: "Notify", at: "", zone: "", daily: false },
    });
  } finally {
    await unmount(component);
  }
});

it("shows a pending continuation in this session and links directly to its turn", async () => {
  const onOpenTurn = vi.fn(() => true);
  const { component, dialog, view, refresh, setSummary, button } = await open(true, 7, "v1", { onOpenTurn, onQuote: vi.fn() });
  try {
    view.enabled = true;
    view.rules = [{ id: "w", sessionId: summary.id, revision: 7, state: "active", continuation: "waiting",
      spec: { reviewUrl: "https://github.com/acme/app/pull/42", reason: "Run tests", zone: "", at: "", daily: false },
      watch: { initialHead: "A", head: "B", unavailable: false } }];
    await refresh("codex");
    expect(dialog.textContent).toContain("local/model · в этом чате");
    expect(dialog.textContent).not.toContain("Исполнитель · codex");
    expect(dialog.textContent).toContain("Событие получено");
    expect(button("Отменить")).toBeDefined();
    view.rules[0].continuation = "here";
    view.results = [{ seq: 9, ruleId: "w", reason: "Run tests", outcome: "changed", checkedAt: "2027-01-01", dueAt: "2027-01-01",
      reviewUrl: "https://github.com/acme/app/pull/42", head: "B",
      execution: { status: "failed", turnId: "t", reason: "history_missing" } }];
    // An earlier completed turn may have reported that the agent could not do the work.
    view.results.push({ ...view.results[0], seq: 8, head: "A", execution: { status: "completed", turnId: "earlier" } });
    await setSummary({ scheduleAlert: "work_failed" });
    expect(dialog.textContent).toContain("Ошибка при выполнении");
    dialog.querySelector<HTMLButtonElement>('[data-testid="schedule-history-toggle"]')!.click();
    await flushAll();
    expect(dialog.textContent).toContain("Агент завершил работу");
    button("Открыть в чате").click();
    expect(onOpenTurn).toHaveBeenCalledWith("t");
  } finally {
    await unmount(component);
  }
});

it.each(["keep", "load", "spent", "renew", "cancelled"])("recovers a working watch draft after a conflict (%s)", async (mode) => {
  const onQuote = vi.fn(() => true);
  const { component, dialog, view, refresh, button, api } = await open(true, 7, "v1", { onQuote });
  try {
    view.enabled = true;
    const reviewUrl = "https://github.com/acme/app/pull/42";
    view.reviewTargets = [reviewUrl];
    const at = mode === "spent" || mode === "renew" ? "2099-07-15T12:00" : "";
    view.rules = [{ id: "w", sessionId: summary.id, revision: 7, state: "active", continuation: "here",
      spec: { reviewUrl, reason: "Fix the review", zone: at ? "UTC" : "", at, daily: false },
      watch: { initialHead: "A", head: "A", unavailable: false }, nextAt: at ? at + ":00Z" : undefined }];
    await refresh();
    button("Изменить").click();
    await flushAll();
    const text = dialog.querySelector<HTMLTextAreaElement>("form textarea")!;
    text.value = "Fix and test. Do not push.";
    text.dispatchEvent(new Event("input", { bubbles: true }));
    const deadline = dialog.querySelector<HTMLInputElement>("input[type='datetime-local']")!;
    const next = mode === "renew" ? "2099-08-16T17:00" : "";
    if (next) {
      deadline.value = next;
      deadline.dispatchEvent(new Event("input", { bubbles: true }));
    }
    const saved = view.rules[0];
    saved.revision++;
    saved.spec.reason = "Explain only";
    delete saved.nextAt;
    if (mode === "cancelled") saved.state = "cancelled";
    await refresh();
    expect(button("Сохранить").disabled).toBe(true);
    expect(dialog.textContent?.includes("Контрольный срок уже снят")).toBe(!!at);
    if (mode === "cancelled") {
      expect(button("Создать как новую")).toBeUndefined();
      button("Вернуть текст в чат").click();
      expect(onQuote).toHaveBeenCalledWith("work", summary.id, expect.stringContaining("Fix and test. Do not push."));
      expect(api.changeSchedule).not.toHaveBeenCalled();
      return;
    }
    button(mode === "load" ? "Загрузить с машины" : "Оставить мои правки").click();
    await flushAll();
    expect(api.changeSchedule).not.toHaveBeenCalled();
    expect(deadline.value).toBe(next);
    if (mode === "load") {
      expect(text.value).toBe("Explain only");
      return;
    }
    button("Сохранить").click();
    await flushAll();
    expect(api.changeSchedule.mock.calls[0][2]).toMatchObject({
      action: "edit", ruleId: "w", expectedSeq: view.seq,
      spec: { reason: "Fix and test. Do not push.", reviewUrl, at: next, zone: next ? "UTC" : "" },
    });
  } finally { await unmount(component); }
});

it("preserves a read-only watch reason when rescheduling a notification", async () => {
  const { api, component, dialog, view, refresh, button } = await open();
  try {
    view.enabled = true;
    const reviewUrl = "https://github.com/example/project/pull/33";
    view.reviewTargets = [reviewUrl];
    const reason = "  Await approval\n";
    view.rules = [{ id: "w", sessionId: summary.id, revision: 7, state: "active",
      spec: { reviewUrl, reason, zone: "UTC", at: "2099-07-15T12:00", daily: false },
      watch: { initialHead: "A", head: "A", unavailable: false }, nextAt: "2099-07-15T12:00:00Z" }];
    await refresh();
    expect(dialog.textContent).toContain("Только уведомление");
    button("Изменить").click();
    await flushAll();
    const deadline = dialog.querySelector<HTMLInputElement>("input[type='datetime-local']")!;
    deadline.value = "2099-08-15T12:00";
    deadline.dispatchEvent(new Event("input", { bubbles: true }));
    await flushAll();
    button("Сохранить").click();
    await flushAll();
    expect(api.changeSchedule.mock.calls[0][2].spec).toMatchObject({ reason, at: deadline.value });
  } finally { await unmount(component); }
});

it("retains multiline instructions and rejects excess text instead of silently clipping it", async () => {
  const { component, dialog, view, refresh, button, api } = await open();
  try {
    view.enabled = true;
    const suffix = "\nDo not commit or publish.";
    const reason = "🎯".repeat(4000 - suffix.length) + suffix;
    view.rules = [{ id: "t", revision: 7, sessionId: summary.id, state: "active", continuation: "here",
      spec: { reason, zone: "UTC", daily: true, at: "09:00" } }];
    await refresh();
    const instruction = dialog.querySelector<HTMLDetailsElement>("#schedule-rule-t details")!;
    expect(instruction.open).toBe(false);
    expect(instruction.querySelector("summary")?.textContent).toBe("Инструкция агенту");
    expect(instruction.querySelector("p")?.textContent).toBe(reason);
    expect(Array.from(dialog.querySelector("#schedule-rule-t h3")!.textContent!).length).toBeLessThan(70);
    button("Изменить").click();
    await flushAll();
    const field = dialog.querySelector<HTMLTextAreaElement>("form textarea")!;
    expect(field.value).toBe(reason);
    expect(field.maxLength).toBe(-1);
    field.value += "!";
    field.dispatchEvent(new Event("input", { bubbles: true }));
    await flushAll();
    expect(dialog.textContent).toContain("4000");
    expect(button("Сохранить").disabled).toBe(true);
    expect(api.changeSchedule).not.toHaveBeenCalled();
    field.value = reason;
    field.dispatchEvent(new Event("input", { bubbles: true }));
    await flushAll();
    api.changeSchedule.mockRejectedValueOnce(new ApiError(400, "bad_request", "expected a reason of 1 to 300 characters"));
    button("Сохранить").click();
    await flushAll();
    expect(api.changeSchedule.mock.calls[0][2].spec?.reason).toBe(reason);
    expect(dialog.textContent).toContain("300 символов");
    expect(field.value).toBe(reason);
  } finally { await unmount(component); }
});

it("does not re-arm a spent deadline when editing a continuation", async () => {
  const { component, dialog, view, refresh, button } = await open();
  try {
    view.enabled = true;
    view.reviewTargets = ["https://github.com/acme/app/pull/42"];
    view.rules = [{ id: "w", sessionId: summary.id, revision: 7, state: "active", continuation: "here",
      spec: { reviewUrl: "https://github.com/acme/app/pull/42", reason: "Run tests", zone: "UTC", at: "2099-07-15T12:00", daily: false },
      watch: { initialHead: "A", head: "B", unavailable: false } }];
    await refresh();
    button("Изменить").click();
    await flushAll();
    expect(dialog.querySelector<HTMLInputElement>("input[type='datetime-local']")!.value).toBe("");
  } finally {
    await unmount(component);
  }
});

it("explains a stopped conversation and a missing history on a timer card", async () => {
  const { component, dialog, view, refresh, setSummary } = await open();
  try {
    view.enabled = true;
    view.rules = [{ id: "timer", sessionId: summary.id, revision: 7, state: "paused", continuation: "here",
      spec: { reason: "Run tests", zone: "UTC", at: "10:00", daily: true }, alert: "changed" }];
    view.results = [{ seq: 9, ruleId: "timer", reason: "Run tests", outcome: "reminder", checkedAt: "2027-01-01", dueAt: "2027-01-01",
      execution: { status: "blocked", reason: "history_missing" } }];
    await refresh();
    await setSummary({ status: "interrupted" });
    const card = dialog.querySelector("#schedule-rule-timer")!;
    expect(card.textContent).toContain("прежнюю историю");
    expect(card.textContent).not.toContain("Новая версия");
    expect(card.textContent).toContain("возобновите автоматизацию");
  } finally {
    await unmount(component);
  }
});

it("explains a lost review target while editing a watch", async () => {
  const { component, dialog, api, view, refresh, button } = await open();
  try {
    view.enabled = true;
    const reviewUrl = "https://github.com/example/project/pull/11";
    view.reviewTargets = [reviewUrl];
    const nextAt = "2099-01-01T11:00:00Z";
    const spec = {
      reason: "release", at: "2099-01-01T11:00", zone: "UTC", daily: false, reviewUrl,
    };
    const watch = { initialHead: "A", head: "A", unavailable: false };
    view.rules = [{ id: "w", sessionId: summary.id, revision: 7, state: "active", spec, watch, nextAt }];
    await refresh();
    button("Изменить").click();
    await flushAll();
    const target = dialog.querySelector("select")!;
    expect(target.value).toBe(reviewUrl);
    expect(dialog.querySelector<HTMLInputElement>("input[type='datetime-local']")!.value).toBe(spec.at);
    view.reviewTargets = [];
    await refresh();
    expect(target.disabled).toBe(true);
    expect(target.selectedOptions[0]?.textContent).toContain("project/pull/11");
    expect(target.selectedOptions[0]?.disabled).toBe(true);
    expect(button("Сохранить").disabled).toBe(true);
    expect(dialog.querySelector('[role="alert"]')?.textContent).toContain("новое наблюдение");
    expect(dialog.textContent).not.toContain("Выберите другой объект");
    expect(api.changeSchedule).not.toHaveBeenCalled();
  } finally {
    await unmount(component);
  }
});

it("addresses a hidden version after cancellation independently of a newer signal", async () => {
  const { component, dialog, api, view, refresh, button } = await open();
  try {
    view.enabled = true;
    const reviewUrl = "https://github.com/example/project/pull/11";
    const spec = { reason: "release", at: "2099-01-01T11:00", zone: "UTC", daily: false, reviewUrl };
    const watch = { initialHead: "A", head: "C", unavailable: false };
    view.rules = [{ id: "w", sessionId: summary.id, revision: 7, state: "cancelled", spec, watch, alert: "changed" }];
    const stamp = "2026-01-01T10:00:00Z";
    const result = { ruleId: "w", reason: "release", reviewUrl, dueAt: stamp, startedAt: stamp, checkedAt: stamp, outcome: "changed" } as const;
    view.results = [
      { ...result, seq: 6, versions: [{ id: "C" }] },
      { ...result, seq: 5, versions: [{ id: "B" }], hidden: true },
    ];
    await refresh();
    expect(button("Проверить сейчас")).toBeUndefined();
    dialog.querySelector<HTMLButtonElement>('[data-testid="schedule-history-toggle"]')!.click();
    await flushAll();
    const actions = [...dialog.querySelectorAll("button")];
    expect(actions.filter((b) => b.textContent?.trim() === "Убрать из сигналов")).toHaveLength(1);
    actions.filter((b) => b.textContent?.trim() === "Отметить проверенной")[1].click();
    await flushAll();
    expect(api.changeSchedule).toHaveBeenLastCalledWith("work", summary.id, {
      action: "ack", expectedSeq: view.seq, ruleId: "w", resultSeq: 5, versionId: "B",
    });
    button("Убрать из сигналов").click();
    await flushAll();
    expect(api.changeSchedule).toHaveBeenLastCalledWith("work", summary.id, {
      action: "dismiss", expectedSeq: view.seq, ruleId: "w", resultSeq: 6,
    });
  } finally {
    await unmount(component);
  }
});

it("rejects a stale owner even when the session ID matches", async () => {
  const { component, dialog } = await open(true, 7, "old-epoch");
  try {
    expect(dialog.textContent).toContain("Не удалось получить состояние");
    expect(dialog.textContent).not.toContain("Включить автоматизации");
  } finally {
    await unmount(component);
  }
});

it("keeps the previous problem reachable past the latest success", async () => {
  const { api, component, view, refresh, button } = await open(true, 7, "v1", { onOpenTurn: vi.fn() });
  try {
    view.problem = { ruleId:"old", reason:"Previous", seq:3, dueAt:"2027-01-01",checkedAt:"2027-01-01",outcome:"changed",execution:{turnId:"bad",status:"failed"} };
    view.results = [{ ...view.problem,seq:5,execution:{turnId:"new",status:"completed"} }];
    await refresh();
    expect(button("Открыть в чате")).toBeTruthy();
    button("Убрать из сигналов").click();
    await flushAll();
    expect(api.changeSchedule).toHaveBeenCalledWith("work",summary.id,{action:"dismiss",ruleId:"old",resultSeq:3,expectedSeq:8});
  } finally { await unmount(component); }
});

it("shows one concise timer problem, keeps the next run separate and refreshes on reconnect without replay", async () => {
  const { component, dialog, api, view, setSummary, setOnline, refresh } = await open();
  try {
    view.enabled = true;
    const reason = "Разбор задач спринта\n" + "Long instruction. ".repeat(140);
    const spec = { reason, at: "2026-12-28T09:00", daily: false, zone: "Europe/Moscow" };
    view.rules = [
      { id: "old", state: "completed", continuation: "here", sessionId: summary.id, revision: 6, spec, alert: "changed" },
      { id: "next", state: "active", continuation: "here", sessionId: summary.id, revision: 7,
        spec: { ...spec, at: "2027-01-11T09:00" }, nextAt: "2027-01-11T06:00:00Z" },
    ];
    const result = {
      seq: 4, ruleId: "old", reason, outcome: "reminder",
      dueAt: "2026-12-28T06:00:00Z", checkedAt: "2026-12-28T08:22:05Z",
      execution: { status: "uncertain", turnId: "old-turn" },
    } as const;
    view.problem = result;
    view.results = [result];
    await refresh();
    await setSummary({ scheduleAlert: "work_uncertain" });
    const problem = dialog.querySelector('[data-testid="schedule-problem"]')!;
    expect(problem.querySelector("h3")?.textContent).toBe("Разбор задач спринта");
    expect(dialog.querySelectorAll("#schedule-rule-next details")).toHaveLength(1);
    expect(problem.textContent).not.toContain("Long instruction");
    expect(problem.querySelector(".text-status-warning-text")?.textContent).toContain("Неизвестно");
    expect(problem.textContent).toContain("по плану");
    expect(problem.textContent).toContain("Повторного запуска не будет");
    expect(dialog.querySelector("#schedule-rule-old")).toBeNull();
    expect(dialog.querySelector("#schedule-rule-next")?.textContent).toContain("2027");
    expect(dialog.textContent).not.toContain("Новая версия");
    await setOnline(false);
    expect(dialog.textContent).toContain("Нет связи с Work");
    view.problem = undefined;
    view.rules[0].alert = undefined;
    view.results = [{ ...result, execution: { status: "completed", turnId: "old-turn" } }];
    await setOnline(true);
    expect(dialog.querySelector('[data-testid="schedule-problem"]')).toBeNull();
    dialog.querySelector<HTMLButtonElement>('[data-testid="schedule-history-toggle"]')!.click();
    await flushAll();
    const row = dialog.querySelector<HTMLDetailsElement>("#schedule-result-4")!;
    expect(row.open).toBe(false);
    expect(row.querySelector("summary")?.textContent).toContain("Агент завершил работу");
    expect(row.querySelector("summary")?.textContent).not.toContain("Long instruction");
    expect(api.changeSchedule).not.toHaveBeenCalled();
  } finally { await unmount(component); }
});

it("distinguishes a stopped run in history from an independent live block on future runs", async () => {
  const { component, dialog, view, refresh, setSummary } = await open();
  try {
    view.enabled = true;
    view.rules = [{ id: "daily", sessionId: summary.id, revision: 7, state: "active", continuation: "here",
      spec: { reason: "Daily report", zone: "UTC", daily: true, at: "09:00" } }];
    view.results = [{ seq: 6, ruleId: "daily", reason: "Daily report", outcome: "reminder",
      dueAt: "2026-12-28T09:00Z", checkedAt: "2026-12-28T09:00Z", hidden: true,
      execution: { status: "interrupted", reason: "stopped" } }];
    await refresh();
    await setSummary({ queuePaused: true, queuedCount: 0 });
    expect(dialog.querySelector('[role="alert"]')?.textContent).toContain("Отправьте сообщение");
    await setSummary({ queuePaused: true, queuedCount: 1 });
    expect(dialog.querySelector('[role="alert"]')?.textContent).toContain("Возобновите очередь");
    await setSummary({ queuePaused: false, queuedCount: 0, hasUncertain: true });
    expect(dialog.querySelector('[role="alert"]')?.textContent).toContain("Автозапуски приостановлены");
    await setSummary({ hasUncertain: false });
    expect(dialog.querySelector('[role="alert"]')).toBeNull();
    dialog.querySelector<HTMLButtonElement>('[data-testid="schedule-history-toggle"]')!.click();
    await flushAll();
    const row = dialog.querySelector("#schedule-result-6")!;
    expect(row.textContent).toContain("Остановлено по команде");
    expect(row.querySelector(".text-status-danger-text, .text-status-warning-text")).toBeNull();
    expect(row.textContent).not.toContain("Убрать из сигналов");
  } finally { await unmount(component); }
});

it("locks schedule form fields while a submission is in flight and restores editing on conflict or limit", async () => {
  const { api, component, view, refresh, button, dialog } = await open();
  try {
    view.enabled = true;
    await refresh();

    button("Добавить").click();
    await flushAll();
    const reason = dialog.querySelector<HTMLTextAreaElement>("form textarea")!;
    reason.value = "Проверить релиз";
    reason.dispatchEvent(new Event("input", { bubbles: true }));
    const at = dialog.querySelector<HTMLInputElement>("input[type='datetime-local']")!;
    at.value = "2099-01-01T10:00";
    at.dispatchEvent(new Event("input", { bubbles: true }));
    await flushAll();

    let rejectRule!: (err: unknown) => void;
    api.changeSchedule.mockImplementationOnce(() => new Promise<void>((_res, rej) => { rejectRule = rej; }));
    dialog.querySelector("form")!.dispatchEvent(new Event("submit", { cancelable: true }));
    await flushAll();
    expect(dialog.querySelector<HTMLFieldSetElement>("form fieldset")?.disabled).toBe(true);
    expect(reason.matches(":disabled")).toBe(true);
    expect(dialog.querySelector<HTMLSelectElement>("select")?.matches(":disabled")).toBe(true);

    rejectRule(new ApiError(409, "conflict", "Stale seq"));
    await flushAll();
    expect(dialog.textContent).toContain("Данные изменились");
    expect(dialog.textContent).not.toContain("32 автоматизации");
    expect(dialog.querySelector<HTMLFieldSetElement>("form fieldset")?.disabled).toBe(false);
    expect(reason.matches(":disabled")).toBe(false);
    expect(reason.value).toBe("Проверить релиз");

    api.changeSchedule.mockRejectedValueOnce(new ApiError(409, "conflict", "Full", { reason: "schedule_limit" }));
    dialog.querySelector("form")!.dispatchEvent(new Event("submit", { cancelable: true }));
    await flushAll();
    expect(dialog.textContent).toContain("32 автоматизации");
    expect(dialog.textContent).not.toContain("Данные изменились");
    expect(reason.value).toBe("Проверить релиз");
  } finally { await unmount(component); }
});

it("refreshes open dialog only when owner work starts or clears", async () => {
  const { component, api, setSummary } = await open();
  try {
    for (const field of ["queuedCount", "pendingDialogsCount", "runningSubagentCount"] as const) {
      const before = api.getSessionSchedules.mock.calls.length;
      await setSummary({ [field]: 1 });
      await setSummary({ [field]: 2 });
      expect(api.getSessionSchedules).toHaveBeenCalledTimes(before + 1);
      await setSummary({ [field]: 0 });
      expect(api.getSessionSchedules).toHaveBeenCalledTimes(before + 2);
    }
  } finally { await unmount(component); }
});

it("refreshes open dialog on first turn and profile change without timers, unrelated fetches, or draft loss", async () => {
  const { api, component, view, setSummary, setProfile, button, dialog } = await open();
  try {
    view.enabled = true;
    await setProfile({ nativeSessionId: undefined, modelId: "lab/fixture" });

    // Unrelated summary updates must not re-fetch schedules.
    const readsBeforeNoise = api.getSessionSchedules.mock.calls.length;
    await setSummary({ title: "Renamed", updatedAt: "2027-01-02T00:00:00Z" });
    expect(api.getSessionSchedules).toHaveBeenCalledTimes(readsBeforeNoise);

    await setProfile({ nativeSessionId: "/tmp/s1.jsonl" });
    expect(api.getSessionSchedules).toHaveBeenCalledTimes(readsBeforeNoise + 1);
    // Open schedule draft survives a live profile/readiness refresh.
    button("Добавить").click();
    await flushAll();
    const textArea = dialog.querySelector<HTMLTextAreaElement>("textarea")!;
    textArea.value = "Несброшенный черновик";
    textArea.dispatchEvent(new Event("input", { bubbles: true }));
    await setProfile({ thinkingLevel: "high" });
    expect(dialog.querySelector<HTMLTextAreaElement>("textarea")?.value).toBe("Несброшенный черновик");
  } finally { await unmount(component); }
});

it("keeps a working delivery visible until the user can acknowledge the outcome", async () => {
  const { api, component, view, refresh, dialog } = await open();
  try {
    view.results = [{ ruleId: "r", reason: "Run checks", seq: 10, outcome: "reminder",
      checkedAt: "2027-01-01", dueAt: "2027-01-01", execution: { status: "delivered" } }];
    await refresh();
    dialog.querySelector<HTMLButtonElement>('[data-testid="schedule-history-toggle"]')!.click();
    await flushAll();
    const card = () => dialog.querySelector("#schedule-result-10")!;
    expect(card().textContent).not.toContain("Убрать из сигналов");
    for (const [reason, detail] of [
      ["process_exited", "Процесс завершился."],
      ["agy_prompt_failed", "Агент не смог обработать запрос."],
      ["claude_turn_failed", "Claude Code не смог завершить работу."],
      ["pi_turn_failed", "Модель не смогла ответить."],
    ]) {
      view.results[0].execution = { status: "failed", reason };
      await refresh();
      expect(card().textContent).toContain("Ошибка при выполнении");
      expect(card().textContent).toContain(detail);
    }
    [...card().querySelectorAll("button")].find(b => b.textContent?.trim() === "Убрать из сигналов")!.click();
    await flushAll();
    expect(api.changeSchedule).toHaveBeenCalledWith("work", summary.id, {
      action: "dismiss", ruleId: "r", resultSeq: 10, expectedSeq: view.seq,
    });
  } finally { await unmount(component); }
});

it("renders redesigned discussion watch card with clickable MR link, exact trigger model, hidden default condition, and settings deep-link", async () => {
  const onEnsureTriggerSettings = vi.fn();
  const onOpenTriggerModelSettings = vi.fn();
  const node: NodeInfo = {
    nodeId: "work",
    name: "Work",
    role: "local",
    state: "online",
    nodeEpoch: "v1",
    supportsNodeSettings: true,
    capabilities: [
      {
        harness: "codex",
        models: [{ id: "gpt-6.3-astra", displayName: "GPT-6.3-Astra", thinkingLevels: ["high"] }],
        supportsThinking: true,
        supportsSteer: true,
        supportsNativeResume: false,
        supportsSubagents: true,
        dialogAnswerMode: "protocol_acked",
        permissionModes: ["default", "full-access"],
        permissionModeKinds: { default: "workspace_on_request", "full-access": "unrestricted" },
      },
      {
        harness: "pi",
        models: [{ id: "example/luna", displayName: "GPT-6-Luna", thinkingLevels: ["low", "medium"] }],
        supportsThinking: true,
        supportsSteer: true,
        supportsNativeResume: true,
        supportsSubagents: false,
        dialogAnswerMode: "protocol_acked",
        permissionModes: [],
      },
    ],
  };
  const filterModel = resolveDiscussionFilterModel({
    node,
    triggerModel: { harness: "pi", modelId: "example/luna", thinkingLevel: "medium" },
    settingsLoaded: true,
    sessionHarness: "codex",
    sessionModelId: "gpt-6.3-astra",
  });
  expect(filterModel).toEqual({ kind: "custom", label: "GPT-6-Luna medium", available: true });

  const { component, dialog, view, refresh, setProfile } = await open(true, 7, "v1", {
    node,
    filterModel,
    chatModelLabel: "GPT-6.3-Astra",
    onEnsureTriggerSettings,
    onOpenTriggerModelSettings,
  });
  try {
    expect(onEnsureTriggerSettings).toHaveBeenCalledTimes(1);
    const mrUrl = "https://git.example.test/team/platform/api/-/merge_requests/531";
    view.enabled = true;
    view.discussionTargets = [mrUrl];
    view.rules = [
      {
        id: "disc-default",
        sessionId: summary.id,
        revision: 7,
        state: "active",
        continuation: "here",
        watch: { initialHead: "aaaa", head: "aaaa", unavailable: false },
        spec: {
          reviewUrl: mrUrl,
          discussion: "work",
          reason: "Разберу замечания и падения CI",
          condition: DEFAULT_DISCUSSION_CONDITION,
          at: "",
          zone: "",
          daily: false,
        },
      },
      {
        id: "disc-custom",
        sessionId: summary.id,
        revision: 7,
        state: "paused",
        continuation: "here",
        watch: { initialHead: "bbbb", head: "bbbb", unavailable: false },
        spec: {
          reviewUrl: mrUrl,
          discussion: "work",
          reason: "Только вопросы безопасности",
          condition: "Security findings only",
          at: "",
          zone: "",
          daily: false,
        },
      },
    ];
    await setProfile({ modelId: "gpt-6.3-astra", permissionMode: "full-access" });
    await refresh("codex");

    const defaultCard = dialog.querySelector("#schedule-rule-disc-default")!;
    const link = defaultCard.querySelector<HTMLAnchorElement>('[data-testid="schedule-rule-target-link"]');
    expect(link?.getAttribute("href")).toBe(mrUrl);
    expect(link?.getAttribute("target")).toBe("_blank");
    expect(link?.getAttribute("rel")).toContain("noopener");
    expect(link?.textContent).toContain("MR !531");
    expect(link?.textContent).toContain("git.example.test/team/platform/api");
    expect(defaultCard.textContent).toContain("Активно");
    expect(defaultCard.textContent).toContain("Комментарии, ревью и падения CI");
    expect(defaultCard.textContent).not.toContain("отбор моделью чата");
    expect(defaultCard.querySelector('[data-testid="schedule-filter-model"]')?.textContent?.trim()).toBe("GPT-6-Luna medium");
    expect(defaultCard.querySelector('[data-testid="schedule-custom-condition"]')).toBeNull();
    expect(defaultCard.querySelector('[data-testid="schedule-run-model"]')?.textContent).toContain("GPT-6.3-Astra · в этом чате");
    expect(defaultCard.textContent).toContain("Полный доступ");

    const customCard = dialog.querySelector("#schedule-rule-disc-custom")!;
    expect(customCard.textContent).toContain("На паузе");
    expect(customCard.querySelector('[data-testid="schedule-custom-condition"]')?.textContent?.trim()).toBe("Security findings only");

    // Clicking settings link closes the schedules modal and triggers settings deep-link.
    defaultCard.querySelector<HTMLButtonElement>('[data-testid="schedule-trigger-settings-btn"]')!.click();
    await flushAll();
    expect(onOpenTriggerModelSettings).toHaveBeenCalledTimes(1);
    expect(document.querySelector('[data-testid="schedule-dialog"]')).toBeNull();

    // showResult auto-expands collapsible history and renders clean CI_FAILED / mixed / comment badges without raw enum text.
    view.results = [
      {
        seq: 42,
        ruleId: "disc-default",
        reason: "Разберу замечания и падения CI",
        outcome: "changed",
        checkedAt: "2027-01-01T10:00:00Z",
        dueAt: "2027-01-01T10:00:00Z",
        reviewUrl: mrUrl,
        versions: [{ id: "ci:gl:p1", state: "CI_FAILED", submittedAt: "2027-01-01T10:00:00Z" }],
      },
      {
        seq: 41,
        ruleId: "disc-default",
        reason: "Смешанное событие",
        outcome: "changed",
        checkedAt: "2027-01-01T09:00:00Z",
        dueAt: "2027-01-01T09:00:00Z",
        reviewUrl: mrUrl,
        versions: [
          { id: "ci:gl:p2", state: "CI_FAILED" },
          { id: "c1", state: "COMMENTED" },
        ],
      },
      {
        seq: 40,
        ruleId: "disc-default",
        reason: "Только комментарий",
        outcome: "changed",
        checkedAt: "2027-01-01T08:00:00Z",
        dueAt: "2027-01-01T08:00:00Z",
        reviewUrl: mrUrl,
        versions: [{ id: "c2", state: "COMMENTED" }],
      },
      {
        seq: 39,
        ruleId: "evicted-discussion",
        reason: "Архивное правило с CI",
        outcome: "changed",
        checkedAt: "2027-01-01T07:00:00Z",
        dueAt: "2027-01-01T07:00:00Z",
        reviewUrl: mrUrl,
        versions: [{ id: "ci:gl:p0", state: "CI_FAILED" }],
      },
    ];
    component.showResult(42);
    await flushAll();
    const reopened = document.querySelector<HTMLElement>('[data-testid="schedule-dialog"]')!;
    expect(reopened.querySelector('[data-testid="schedule-history-section"]')).not.toBeNull();
    const ciOnlyCard = reopened.querySelector("#schedule-result-42")!;
    const ciOnlyBadge = ciOnlyCard.querySelector("summary span.flex > span");
    expect(ciOnlyBadge?.textContent?.trim()).toBe("Сбой CI");
    expect(ciOnlyBadge?.className).toContain("text-status-danger-text");
    expect(ciOnlyCard.textContent).toContain("ci:gl:p1");
    expect(ciOnlyCard.textContent).toContain("Сбой CI");
    expect(ciOnlyCard.textContent).not.toContain("CI_FAILED");
    const mixedCard = reopened.querySelector("#schedule-result-41")!;
    const mixedBadge = mixedCard.querySelector("summary span.flex > span");
    expect(mixedBadge?.textContent?.trim()).toBe("Обсуждение и CI");
    expect(mixedBadge?.className).toContain("text-status-warning-text");
    expect(mixedCard.textContent).toContain("Сбой CI");
    expect(mixedCard.textContent).not.toContain("CI_FAILED");
    const commentsOnlyCard = reopened.querySelector("#schedule-result-40")!;
    const commentsOnlyBadge = commentsOnlyCard.querySelector("summary span.flex > span");
    expect(commentsOnlyBadge?.textContent?.trim()).toBe("Обсуждение");
    expect(commentsOnlyBadge?.className).toContain("text-text-secondary");
    const evictedCiCard = reopened.querySelector("#schedule-result-39")!;
    const evictedCiBadge = evictedCiCard.querySelector("summary span.flex > span");
    expect(evictedCiBadge?.textContent?.trim()).toBe("Сбой CI");
    expect(evictedCiBadge?.className).toContain("text-status-danger-text");
  } finally {
    await unmount(component);
  }
});

it("collapses paginated history in one click on the footer toggle while keeping К последним for paging", async () => {
  const { component, api, dialog, view, refresh, button } = await open();
  try {
    view.enabled = true;
    view.results = Array.from({ length: 100 }, (_, i) => ({
      seq: 200 - i,
      ruleId: "r",
      reason: `Check ${i}`,
      outcome: "reminder" as const,
      checkedAt: "2027-01-01T10:00:00Z",
      dueAt: "2027-01-01T10:00:00Z",
    }));
    await refresh();

    const toggle = () => dialog.querySelector<HTMLButtonElement>('[data-testid="schedule-history-toggle"]')!;
    toggle().click();
    await flushAll();
    expect(dialog.querySelector('[data-testid="schedule-history-section"]')).not.toBeNull();

    // Load older page so before !== undefined.
    button("Ещё").click();
    await flushAll();
    expect(api.getSessionSchedules).toHaveBeenLastCalledWith("work", summary.id, 101);
    expect(button("К последним")).toBeDefined();

    // "К последним" stays open and returns to page 1.
    button("К последним").click();
    await flushAll();
    expect(dialog.querySelector('[data-testid="schedule-history-section"]')).not.toBeNull();
    expect(button("К последним")).toBeUndefined();

    // Navigate to older page again, then collapse history with ONE click on schedule-history-toggle.
    button("Ещё").click();
    await flushAll();
    expect(button("К последним")).toBeDefined();
    expect(toggle().getAttribute("aria-expanded")).toBe("true");
    toggle().click();
    await flushAll();
    expect(dialog.querySelector('[data-testid="schedule-history-section"]')).toBeNull();
    expect(toggle().getAttribute("aria-expanded")).toBe("false");
  } finally {
    await unmount(component);
  }
});

it("re-runs onEnsureTriggerSettings when node epoch changes while schedules dialog stays open", async () => {
  const onEnsureTriggerSettings = vi.fn();
  const { component, setEpoch } = await open(true, 7, "v1", { onEnsureTriggerSettings });
  try {
    expect(onEnsureTriggerSettings).toHaveBeenCalledTimes(1);
    await setEpoch("v2");
    expect(onEnsureTriggerSettings).toHaveBeenCalledTimes(2);
  } finally {
    await unmount(component);
  }
});

it("resolveDiscussionFilterModel handles custom, unavailable, chat, and unknown states", () => {
  const baseNode: Pick<NodeInfo, "capabilities" | "state" | "supportsNodeSettings"> = {
    state: "online",
    supportsNodeSettings: true,
    capabilities: [
      {
        harness: "codex",
        models: [{ id: "gpt-6.3-astra", displayName: "GPT-6.3-Astra" }],
        supportsThinking: true,
        supportsSteer: true,
        supportsNativeResume: false,
        supportsSubagents: true,
        dialogAnswerMode: "protocol_acked",
        permissionModes: [],
      },
      {
        harness: "pi",
        availability: "auth_required",
        models: [{ id: "example/luna", displayName: "GPT-6-Luna" }],
        supportsThinking: true,
        supportsSteer: true,
        supportsNativeResume: true,
        supportsSubagents: false,
        dialogAnswerMode: "protocol_acked",
        permissionModes: [],
      },
    ],
  };

  expect(resolveDiscussionFilterModel({
    node: baseNode,
    triggerModel: null,
    settingsLoaded: true,
    sessionHarness: "codex",
    sessionModelId: "gpt-6.3-astra",
  })).toEqual({ kind: "chat", label: "GPT-6.3-Astra", available: true });

  expect(resolveDiscussionFilterModel({
    node: baseNode,
    triggerModel: { harness: "pi", modelId: "example/luna", thinkingLevel: "medium" },
    settingsLoaded: true,
    sessionHarness: "codex",
    sessionModelId: "gpt-6.3-astra",
  })).toMatchObject({ kind: "custom_unavailable", label: "GPT-6-Luna medium", available: false });

  expect(resolveDiscussionFilterModel({
    node: baseNode,
    triggerModel: null,
    settingsLoaded: false,
    sessionHarness: "codex",
    sessionModelId: "gpt-6.3-astra",
  })).toEqual({ kind: "unknown" });

  expect(resolveDiscussionFilterModel({
    node: { ...baseNode, supportsNodeSettings: false },
    triggerModel: null,
    settingsLoaded: true,
    sessionHarness: "codex",
    sessionModelId: "gpt-6.3-astra",
  })).toEqual({ kind: "unknown" });
});
